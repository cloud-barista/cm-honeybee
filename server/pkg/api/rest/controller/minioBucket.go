package controller

import (
	"errors"
	"strings"

	serverCommon "github.com/cloud-barista/cm-honeybee/server/common"
	"github.com/cloud-barista/cm-honeybee/server/dao"
	"github.com/cloud-barista/cm-honeybee/server/lib/spider"
	"github.com/cloud-barista/cm-honeybee/server/pkg/api/rest/model"
	"github.com/jollaman999/utils/logger"
)

// errMinIOBucketSSHTunnel refuses an ssh-tunnel connection: import/bucket
// reads the bucket from the server, and only the agent on the source host can
// reach a bucket behind the tunnel.
var errMinIOBucketSSHTunnel = errors.New("import/bucket reads the bucket directly and supports os_access_type " +
	model.AccessTypeDirect + " only; use import/objectstorage for an " + model.AccessTypeSSHTunnel + " connection")

// getS3EndpointBucketDetail reads a bucket of a minio connection's endpoint,
// kept in a variable so tests can stand in for the endpoint.
var getS3EndpointBucketDetail = spider.GetS3EndpointBucketDetail

// minioBucketImportPlans collects the bucket of every connection of a minio
// source group.
func minioBucketImportPlans(conns []model.ConnectionInfo, opts importInfraOptions) []connImportPlan {
	plans := []connImportPlan{}
	for i := range conns {
		plans = append(plans, connImportPlan{conn: conns[i], steps: []importStep{{
			kind: model.ImportKindBucket,
			run: func(connID string) error {
				return doImportMinIOBucket(connID, opts)
			},
		}}})
	}

	return plans
}

// doImportMinIOBucket reads the os_scan_bucket of a minio connection the way a
// CSP bucket is read and stores it where a CSP bucket is stored, so bucket
// refined gives it in the same model. An ssh-tunnel connection is refused
// before any record is touched. A failure after that is kept on the record, as
// for a CSP bucket.
func doImportMinIOBucket(connID string, opts importInfraOptions) error {
	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return err
	}
	sourceGroup, err := dao.SourceGroupGet(connectionInfo.SourceGroupID)
	if err != nil {
		return err
	}
	if !serverCommon.IsMinIOType(sourceGroup.Type) {
		return errors.New("the connection is not of a minio source group")
	}
	if !isDirectMinIO(sourceGroup, connectionInfo) {
		return errMinIOBucketSSHTunnel
	}

	if err := collectMinIOBucket(sourceGroup, connectionInfo, opts); err != nil {
		if markErr := markBucketRecordFailed(connectionInfo.ID); markErr != nil {
			logger.Println(logger.ERROR, false, "Error occurred while marking the bucket as failed."+
				" (ConnectionID="+connectionInfo.ID+", Error="+markErr.Error()+")")
		}
		errMsg := "Error occurred while getting the bucket information." +
			" (ConnectionID=" + connectionInfo.ID + ", Error=" + err.Error() + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return errors.New(errMsg)
	}

	return nil
}

// collectMinIOBucket reaches the endpoint resolveS3Endpoint gives for the
// connection with its own keys and stores the bucket with the endpoint as its
// data address. The bucket's region is not looked up: refined names the
// group's region_name.
func collectMinIOBucket(sg *model.SourceGroup, ci *model.ConnectionInfo, opts importInfraOptions) error {
	bucket := strings.TrimSpace(ci.OSScanBucket)
	if bucket == "" {
		return errors.New("os_scan_bucket is empty")
	}
	if err := hydrateSecrets(ci); err != nil {
		return err
	}
	endpoint, region, useSSL, bucketLookup, err := resolveS3Endpoint(sg, ci)
	if err != nil {
		return err
	}

	d, err := getS3EndpointBucketDetail(spider.S3Endpoint{
		Endpoint:     endpoint,
		AccessKey:    ci.OSAccessKeyId,
		SecretKey:    ci.OSSecretAccessKey,
		UseSSL:       useSSL,
		Region:       region,
		BucketLookup: bucketLookup,
	}, bucket, opts.CountObjects)
	if err != nil {
		return err
	}
	for _, e := range d.Errors {
		logger.Println(logger.WARN, false, "bucket '"+d.Name+"': "+e+" (ConnectionID="+ci.ID+")")
	}

	return storeBucketDetail(ci.ID, endpoint, "", d)
}
