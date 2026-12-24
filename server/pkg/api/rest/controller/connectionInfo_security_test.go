package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloud-barista/cm-honeybee/server/common"
	"github.com/cloud-barista/cm-honeybee/server/pkg/api/rest/model"
	"github.com/labstack/echo/v4"
)

func TestCheckSSHTargetChangeSecrets(t *testing.T) {
	t.Run("no original ip skips check", func(t *testing.T) {
		ci := &model.ConnectionInfo{IPAddress: "10.0.0.2", SSHPort: "22", User: "ubuntu", Password: "pw"}
		changed, err := checkSSHTargetChangeSecrets("", "", "", ci, &model.CreateConnectionInfoReq{})
		if err != nil || changed {
			t.Fatalf("got changed=%v err=%v, want false, nil", changed, err)
		}
	})

	t.Run("unchanged target keeps secrets", func(t *testing.T) {
		ci := &model.ConnectionInfo{IPAddress: "10.0.0.1", SSHPort: "22", User: "ubuntu", Password: "pw", SSHHostKey: "ssh-ed25519 AAA"}
		changed, err := checkSSHTargetChangeSecrets("10.0.0.1", "22", "ubuntu", ci, &model.CreateConnectionInfoReq{})
		if err != nil || changed {
			t.Fatalf("got changed=%v err=%v, want false, nil", changed, err)
		}
		if ci.Password != "pw" || ci.SSHHostKey != "ssh-ed25519 AAA" {
			t.Fatalf("unexpected mutation: %+v", ci)
		}
	})

	t.Run("target change without credentials fails", func(t *testing.T) {
		ci := &model.ConnectionInfo{IPAddress: "10.0.0.2", SSHPort: "22", User: "ubuntu", Password: "pw"}
		if _, err := checkSSHTargetChangeSecrets("10.0.0.1", "22", "ubuntu", ci, &model.CreateConnectionInfoReq{}); err == nil {
			t.Fatal("expected error when SSH target changes without fresh credentials")
		}
	})

	t.Run("target change with password clears hydrated key and host key", func(t *testing.T) {
		ci := &model.ConnectionInfo{IPAddress: "10.0.0.1", SSHPort: "2222", User: "ubuntu", Password: "new", PrivateKey: "old-key", SSHHostKey: "ssh-ed25519 AAA"}
		changed, err := checkSSHTargetChangeSecrets("10.0.0.1", "22", "ubuntu", ci, &model.CreateConnectionInfoReq{Password: "new"})
		if err != nil || !changed {
			t.Fatalf("got changed=%v err=%v, want true, nil", changed, err)
		}
		if ci.PrivateKey != "-" || ci.SSHHostKey != "" {
			t.Fatalf("expected private key '-' and empty host key, got key=%q hostKey=%q", ci.PrivateKey, ci.SSHHostKey)
		}
	})

	t.Run("target change with private key clears hydrated password and host key", func(t *testing.T) {
		ci := &model.ConnectionInfo{IPAddress: "10.0.0.1", SSHPort: "22", User: "root", Password: "old-pw", PrivateKey: "new-key", SSHHostKey: "ssh-ed25519 AAA"}
		changed, err := checkSSHTargetChangeSecrets("10.0.0.1", "22", "ubuntu", ci, &model.CreateConnectionInfoReq{PrivateKey: "new-key"})
		if err != nil || !changed {
			t.Fatalf("got changed=%v err=%v, want true, nil", changed, err)
		}
		if ci.Password != "" || ci.SSHHostKey != "" {
			t.Fatalf("expected empty password and empty host key, got pw=%q hostKey=%q", ci.Password, ci.SSHHostKey)
		}
	})
}

func TestUpdateConnectionInfoRequiresFreshCredentialsOnTargetChange(t *testing.T) {
	openTestDB(t)
	origHydrate := hydrateSecrets
	hydrateSecrets = func(ci *model.ConnectionInfo) error { return nil }
	t.Cleanup(func() { hydrateSecrets = origHydrate })

	createConnection(t,
		&model.SourceGroup{ID: "sg-ssh", Name: "ssh", Type: common.SourceGroupTypeOnprem},
		&model.ConnectionInfo{ID: "c-ssh", Name: "c-ssh", SourceGroupID: "sg-ssh", IPAddress: "10.0.0.1", SSHPort: "22", User: "ubuntu", Password: "secret"})
	createConnection(t,
		&model.SourceGroup{ID: "sg-db", Name: "db", Type: common.SourceGroupTypeDB},
		&model.ConnectionInfo{ID: "c-db", Name: "c-db", SourceGroupID: "sg-db", DBType: "mysql", DBHost: "db1.local", DBPort: "3306", DBUsername: "app", DBPassword: "secret", DBAccessType: model.AccessTypeDirect})
	createConnection(t,
		&model.SourceGroup{ID: "sg-minio", Name: "minio", Type: common.SourceGroupTypeMinIO, ProviderName: "onprem"},
		&model.ConnectionInfo{ID: "c-minio", Name: "c-minio", SourceGroupID: "sg-minio", OSEndpoint: "http://s3-1.local:9000", OSAccessKeyId: "ak1", OSSecretAccessKey: "sk1", OSScanBucket: "bucket", OSAccessType: model.AccessTypeDirect})

	cases := []struct {
		name   string
		sgID   string
		connID string
		body   model.CreateConnectionInfoReq
		want   string
	}{
		{
			name:   "ssh target change without secret",
			sgID:   "sg-ssh",
			connID: "c-ssh",
			body:   model.CreateConnectionInfoReq{IPAddress: "10.0.0.2"},
			want:   "requires re-entering password or private_key",
		},
		{
			name:   "db target change without db_password",
			sgID:   "sg-db",
			connID: "c-db",
			body:   model.CreateConnectionInfoReq{DBHost: "db2.local"},
			want:   "requires re-entering db_password",
		},
		{
			name:   "minio target change without os_secret_access_key",
			sgID:   "sg-minio",
			connID: "c-minio",
			body:   model.CreateConnectionInfoReq{OSEndpoint: "http://s3-2.local:9000"},
			want:   "requires re-entering os_secret_access_key",
		},
	}

	e := echo.New()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPut, "/", bytes.NewReader(raw))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)
			c.SetParamNames("sgId", "connId")
			c.SetParamValues(tc.sgID, tc.connID)

			if err := UpdateConnectionInfo(c); err != nil {
				t.Fatalf("UpdateConnectionInfo returned error: %v", err)
			}
			if rec.Code == http.StatusOK {
				t.Fatalf("expected non-200 status, got 200: %s", rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("body %q does not contain %q", rec.Body.String(), tc.want)
			}
		})
	}
}

func TestValidateKubeconfigRejectsUnsafeFields(t *testing.T) {
	valid := `apiVersion: v1
kind: Config
clusters:
- name: demo
  cluster:
    server: https://127.0.0.1:6443
users:
- name: demo
  user:
    token: abc
`
	if err := validateKubeconfig(valid); err != nil {
		t.Fatalf("expected valid kubeconfig, got error: %v", err)
	}

	badConfigs := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "user exec",
			yaml: "kind: Config\nclusters:\n- cluster:\n    server: https://127.0.0.1\nusers:\n- user:\n    exec:\n      command: /bin/sh\n",
			want: "exec",
		},
		{
			name: "user auth-provider",
			yaml: "kind: Config\nclusters:\n- cluster:\n    server: https://127.0.0.1\nusers:\n- user:\n    auth-provider:\n      name: gcp\n",
			want: "auth-provider",
		},
		{
			name: "user tokenFile",
			yaml: "kind: Config\nclusters:\n- cluster:\n    server: https://127.0.0.1\nusers:\n- user:\n    tokenFile: /etc/passwd\n",
			want: "tokenFile",
		},
		{
			name: "user client-certificate",
			yaml: "kind: Config\nclusters:\n- cluster:\n    server: https://127.0.0.1\nusers:\n- user:\n    client-certificate: /tmp/a\n",
			want: "client-certificate",
		},
		{
			name: "user client-key",
			yaml: "kind: Config\nclusters:\n- cluster:\n    server: https://127.0.0.1\nusers:\n- user:\n    client-key: /tmp/k\n",
			want: "client-key",
		},
		{
			name: "cluster certificate-authority",
			yaml: "kind: Config\nclusters:\n- cluster:\n    server: https://127.0.0.1\n    certificate-authority: /etc/passwd\n",
			want: "certificate-authority",
		},
	}

	for _, tc := range badConfigs {
		t.Run(tc.name, func(t *testing.T) {
			err := validateKubeconfig(tc.yaml)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}
