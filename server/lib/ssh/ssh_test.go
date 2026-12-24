package ssh

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloud-barista/cm-honeybee/server/pkg/api/rest/model"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

type delayedChunk struct {
	due  time.Time
	data []byte
}

// delayLine delivers each Write to the underlying writer at (write time +
// latency). Writes are queued with their timestamp, so messages in flight
// overlap instead of being delayed one after another.
type delayLine struct {
	dst     io.WriteCloser
	latency time.Duration

	mu     sync.Mutex
	cond   *sync.Cond
	queue  []delayedChunk
	closed bool
	done   chan struct{}
}

func newDelayLine(dst io.WriteCloser, latency time.Duration) *delayLine {
	d := &delayLine{dst: dst, latency: latency, done: make(chan struct{})}
	d.cond = sync.NewCond(&d.mu)
	go d.run()
	return d
}

func (d *delayLine) run() {
	defer close(d.done)
	for {
		d.mu.Lock()
		for len(d.queue) == 0 && !d.closed {
			d.cond.Wait()
		}
		if len(d.queue) == 0 {
			d.mu.Unlock()
			_ = d.dst.Close()
			return
		}
		c := d.queue[0]
		d.queue = d.queue[1:]
		d.mu.Unlock()

		if wait := time.Until(c.due); wait > 0 {
			time.Sleep(wait)
		}
		if _, err := d.dst.Write(c.data); err != nil {
			// Reader is gone; drop the rest.
			d.mu.Lock()
			d.queue = nil
			d.closed = true
			d.mu.Unlock()
			_ = d.dst.Close()
			return
		}
	}
}

func (d *delayLine) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, io.ErrClosedPipe
	}
	d.queue = append(d.queue, delayedChunk{due: time.Now().Add(d.latency), data: append([]byte(nil), p...)})
	d.cond.Signal()
	return len(p), nil
}

func (d *delayLine) Close() error {
	d.mu.Lock()
	d.closed = true
	d.cond.Signal()
	d.mu.Unlock()
	<-d.done
	return nil
}

type serverConn struct {
	io.Reader
	io.WriteCloser
}

func (s serverConn) Close() error { return s.WriteCloser.Close() }

// newTestSFTPClient starts an in-memory SFTP request server with the given
// handlers and returns a client connected to it. If latency > 0, every
// server->client write is delivered latency later via a delay line (not a
// per-message serial sleep), simulating a high-latency link.
func newTestSFTPClient(t *testing.T, h sftp.Handlers, latency time.Duration, opts ...sftp.ClientOption) *sftp.Client {
	t.Helper()

	c2sR, c2sW := io.Pipe() // client -> server
	s2cR, s2cW := io.Pipe() // server -> client

	var srvW io.WriteCloser = s2cW
	if latency > 0 {
		srvW = newDelayLine(s2cW, latency)
	}

	srv := sftp.NewRequestServer(serverConn{Reader: c2sR, WriteCloser: srvW}, h)
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.Serve()
	}()

	client, err := sftp.NewClientPipe(s2cR, c2sW, opts...)
	if err != nil {
		_ = c2sW.Close()
		_ = s2cR.Close()
		t.Fatalf("sftp.NewClientPipe: %v", err)
	}

	t.Cleanup(func() {
		_ = c2sW.Close() // server sees EOF and Serve returns
		<-srvDone
		_ = srv.Close() // closes the server->client side so the client's receive loop ends
		_ = client.Close()
		_ = c2sR.Close()
		_ = s2cR.Close()
	})
	return client
}

type failingWriter struct{}

func (failingWriter) Filewrite(*sftp.Request) (io.WriterAt, error) {
	return failingWriterAt{}, nil
}

type failingWriterAt struct{}

func (failingWriterAt) WriteAt([]byte, int64) (int, error) {
	return 0, errors.New("disk full")
}

func TestCopyFileToSFTPAsReturnsWriteError(t *testing.T) {
	h := sftp.InMemHandler()
	h.FilePut = failingWriter{}
	c := newTestSFTPClient(t, h, 0)

	err := (&SSH{}).copyFileToSFTPAs(c, "sourceFiles/copyAgent.sh", "/copyAgent.sh")
	if err == nil {
		t.Fatal("expected copy error, got nil")
	}
}

func writeRandomFile(t *testing.T, size int) (string, []byte) {
	t.Helper()
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "src.bin")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return src, data
}

func TestSFTPUploadUnderLatency(t *testing.T) {
	const latency = 50 * time.Millisecond
	src, data := writeRandomFile(t, 8<<20)

	// 8 MiB / 32 KiB = 256 chunks; sequential upload needs >= 256 * 50ms = 12.8s.
	c := newTestSFTPClient(t, sftp.InMemHandler(), latency, sftpClientOptions...)
	start := time.Now()
	if err := copyLocalFileToSFTP(c, src, "/agent"); err != nil {
		t.Fatal(err)
	}
	d := time.Since(start)
	t.Logf("concurrent upload took %v", d)
	if d > 5*time.Second {
		t.Fatalf("upload took %v, want < 5s", d)
	}

	f, err := c.Open("/agent")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("uploaded content differs from source")
	}
}

// Control: without the option the same delay line makes the upload sequential,
// so the speedup above comes from sftpClientOptions.
func TestSFTPUploadSequentialWithoutOptions(t *testing.T) {
	const latency = 20 * time.Millisecond
	src, _ := writeRandomFile(t, 1<<20)

	c := newTestSFTPClient(t, sftp.InMemHandler(), latency)
	start := time.Now()
	if err := copyLocalFileToSFTP(c, src, "/agent"); err != nil {
		t.Fatal(err)
	}
	d := time.Since(start)
	t.Logf("sequential upload took %v", d)
	if floor := 32 * latency; d < floor {
		t.Fatalf("upload took %v, want >= %v", d, floor)
	}
}

func generateTestSSHPublicKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return sshPub
}

func TestHostKeyCallbackTOFU(t *testing.T) {
	key1 := generateTestSSHPublicKey(t)
	key2 := generateTestSSHPublicKey(t)
	wantPinned := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key1)))

	ci := &model.ConnectionInfo{
		IPAddress: "192.0.2.10",
		SSHPort:   "22",
	}
	cb := (&SSH{}).hostKeyCallback(ci)

	// First connect learns and pins the host key.
	if err := cb("192.0.2.10:22", nil, key1); err != nil {
		t.Fatalf("first connect failed: %v", err)
	}
	if ci.SSHHostKey != wantPinned {
		t.Fatalf("pinned key = %q, want %q", ci.SSHHostKey, wantPinned)
	}

	// Matching key succeeds.
	if err := cb("192.0.2.10:22", nil, key1); err != nil {
		t.Fatalf("matching key failed: %v", err)
	}

	// Mismatched key is rejected.
	err := cb("192.0.2.10:22", nil, key2)
	if err == nil {
		t.Fatal("expected mismatch error, got nil")
	}
	if !strings.Contains(err.Error(), "SSH host key mismatch") {
		t.Fatalf("unexpected error: %v", err)
	}
}
