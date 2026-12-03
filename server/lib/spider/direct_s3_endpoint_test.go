package spider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
)

// s3EndpointServer is an endpoint holding the bucket "bkt" with versioning on,
// a tag and one 5 byte object, and nothing configured otherwise. It answers
// the bucket listing unless listDenied.
func s3EndpointServer(t *testing.T, listDenied bool) S3Endpoint {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		deny := func(code string, status int) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>` + code +
				`</Code><Message>no</Message></Error>`))
		}
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/":
			if listDenied {
				deny("AccessDenied", http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(`<ListAllMyBucketsResult><Owner><ID>o</ID></Owner><Buckets>` +
				`<Bucket><Name>bkt</Name><CreationDate>2025-01-02T03:04:05.000Z</CreationDate></Bucket>` +
				`</Buckets></ListAllMyBucketsResult>`))
		case strings.Trim(r.URL.Path, "/") != "bkt":
			deny("NoSuchBucket", http.StatusNotFound)
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusOK)
		case q.Has("versioning"):
			_, _ = w.Write([]byte(`<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`))
		case q.Has("cors"):
			deny("NoSuchCORSConfiguration", http.StatusNotFound)
		case q.Has("encryption"):
			deny(codeNoEncryption, http.StatusNotFound)
		case q.Has("policy"):
			deny("NoSuchBucketPolicy", http.StatusNotFound)
		case q.Has("tagging"):
			_, _ = w.Write([]byte(`<Tagging><TagSet><Tag><Key>team</Key><Value>a</Value></Tag></TagSet></Tagging>`))
		default:
			_, _ = w.Write([]byte(`<ListBucketResult><Name>bkt</Name><KeyCount>1</KeyCount><IsTruncated>false</IsTruncated>` +
				`<Contents><Key>k</Key><Size>5</Size></Contents></ListBucketResult>`))
		}
	}))
	t.Cleanup(srv.Close)

	return S3Endpoint{Endpoint: strings.TrimPrefix(srv.URL, "http://"), AccessKey: "a", SecretKey: "b", Region: "us-east-1"}
}

// A bucket of the endpoint is read with the items of a CSP bucket and the
// creation date of the listing.
func TestGetS3EndpointBucketDetail(t *testing.T) {
	d, err := GetS3EndpointBucketDetail(s3EndpointServer(t, false), "bkt", true)
	if err != nil {
		t.Fatal(err)
	}
	if d.NothingRead() || !d.VersioningEnabled || d.Tags["team"] != "a" || d.EncryptionEnabled || d.IsPublic {
		t.Errorf("detail = %+v, want versioning and the tag only", d)
	}
	if !d.ObjectsCounted || d.ObjectCount != 1 || d.TotalSizeBytes != 5 {
		t.Errorf("counts = %v %d %d, want 1 object of 5 bytes", d.ObjectsCounted, d.ObjectCount, d.TotalSizeBytes)
	}
	if d.CreationDate != "2025-01-02T03:04:05Z" {
		t.Errorf("creation date = %q", d.CreationDate)
	}
}

// Keys that may not list buckets still read the bucket, without a creation
// date; a bucket the endpoint does not have is an error.
func TestGetS3EndpointBucketDetail_ListDeniedAndMissing(t *testing.T) {
	e := s3EndpointServer(t, true)
	d, err := GetS3EndpointBucketDetail(e, "bkt", false)
	if err != nil {
		t.Fatal(err)
	}
	if d.CreationDate != "" || !d.VersioningEnabled {
		t.Errorf("detail = %+v, want read without a creation date", d)
	}

	if _, err := GetS3EndpointBucketDetail(e, "absent", false); err == nil ||
		!strings.Contains(err.Error(), "bucket 'absent' was not found at "+e.Endpoint) {
		t.Errorf("err = %v, want not found", err)
	}
}

func TestS3EndpointRouting(t *testing.T) {
	for in, want := range map[string]minio.BucketLookupType{
		"": minio.BucketLookupAuto, "dns": minio.BucketLookupDNS, "PATH": minio.BucketLookupPath,
	} {
		if got := s3EndpointBucketLookup(in); got != want {
			t.Errorf("lookup %q = %v, want %v", in, got, want)
		}
	}
	for in, want := range map[string]bool{
		"acct.blob.core.windows.net": true, "ACCT.blob.core.windows.net:443": true,
		"s3.ap-northeast-2.amazonaws.com": false, "blob.core.windows.net.example": false,
	} {
		if got := isAzureBlobEndpoint(in); got != want {
			t.Errorf("azure %q = %v, want %v", in, got, want)
		}
	}
}
