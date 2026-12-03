package spider

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Endpoint is an S3-compatible endpoint reached with keys of its own, the way
// a connection of a minio source group gives it, rather than through the
// credential of a CSP source group (s3ConnRule).
type S3Endpoint struct {
	// Endpoint is host[:port], without a scheme.
	Endpoint  string
	AccessKey string
	SecretKey string
	UseSSL    bool
	// Region is the signing region. "" lets minio-go ask the bucket for it.
	Region string
	// BucketLookup is "" (auto), "dns" or "path".
	BucketLookup string
}

// isAzureBlobEndpoint reports whether the endpoint is an Azure storage
// account, which is read through azblob rather than the S3 API, as data-mig
// does for the same endpoint.
func isAzureBlobEndpoint(endpoint string) bool {
	host := strings.ToLower(endpoint)
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	return strings.HasSuffix(host, ".blob.core.windows.net")
}

func s3EndpointBucketLookup(lookup string) minio.BucketLookupType {
	switch strings.ToLower(strings.TrimSpace(lookup)) {
	case "dns":
		return minio.BucketLookupDNS
	case "path":
		return minio.BucketLookupPath
	}
	return minio.BucketLookupAuto
}

func newS3EndpointClient(e S3Endpoint) (*minio.Client, error) {
	return minio.New(e.Endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(e.AccessKey, e.SecretKey, ""),
		Secure:       e.UseSSL,
		Region:       e.Region,
		BucketLookup: s3EndpointBucketLookup(e.BucketLookup),
	})
}

// GetS3EndpointBucketDetail reads the same items as GetS3BucketDetail of one
// bucket of the endpoint. A bucket the endpoint does not have is an error, as
// is a failure to ask it at all. CreationDate is taken from the bucket listing
// when the keys may list buckets, and left empty otherwise.
func GetS3EndpointBucketDetail(e S3Endpoint, bucketName string, countObjects bool) (*S3BucketDetail, error) {
	return withTimeout(bucketDetailTimeout, func() (*S3BucketDetail, error) {
		return getS3EndpointBucketDetail(e, bucketName, countObjects)
	})
}

func getS3EndpointBucketDetail(e S3Endpoint, bucketName string, countObjects bool) (*S3BucketDetail, error) {
	if err := mustNonEmpty("BucketName", bucketName); err != nil {
		return nil, err
	}
	if err := mustNonEmpty("Endpoint", e.Endpoint); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), bucketDetailTimeout)
	defer cancel()

	if isAzureBlobEndpoint(e.Endpoint) {
		return azureContainerDetail(ctx, &s3ConnInfo{
			ProviderName: "AZURE",
			Endpoint:     e.Endpoint,
			AccessKey:    e.AccessKey,
			SecretKey:    e.SecretKey,
			UseSSL:       true,
		}, bucketName, countObjects)
	}

	client, err := newS3EndpointClient(e)
	if err != nil {
		return nil, err
	}
	exists, err := client.BucketExists(ctx, bucketName)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, errors.New("bucket '" + bucketName + "' was not found at " + e.Endpoint)
	}

	d := s3BucketDetail(ctx, client, bucketName, countObjects)
	d.CreationDate = s3EndpointBucketCreationDate(ctx, client, bucketName)
	return d, nil
}

// s3EndpointBucketCreationDate finds the bucket in the listing. Keys limited
// to one bucket may not list buckets; the date is then left unknown.
func s3EndpointBucketCreationDate(ctx context.Context, client *minio.Client, bucketName string) string {
	buckets, err := client.ListBuckets(ctx)
	if err != nil {
		return ""
	}
	for _, b := range buckets {
		if b.Name == bucketName && !b.CreationDate.IsZero() {
			return b.CreationDate.Format(time.RFC3339Nano)
		}
	}
	return ""
}
