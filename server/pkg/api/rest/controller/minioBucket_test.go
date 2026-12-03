package controller

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	storagemodel "github.com/cloud-barista/cm-beetle/imdl/storage-model"
	"github.com/cloud-barista/cm-honeybee/server/common"
	"github.com/cloud-barista/cm-honeybee/server/dao"
	"github.com/cloud-barista/cm-honeybee/server/db"
	"github.com/cloud-barista/cm-honeybee/server/lib/spider"
	"github.com/cloud-barista/cm-honeybee/server/pkg/api/rest/model"
)

var (
	minioOnpremGroup = &model.SourceGroup{ID: "sg-minio-onprem", Name: "sg-minio-onprem",
		Type: common.SourceGroupTypeMinIO, ProviderName: "onprem"}
	minioAWSGroup = &model.SourceGroup{ID: "sg-minio-aws", Name: "sg-minio-aws",
		Type: common.SourceGroupTypeMinIO, ProviderName: "aws", RegionName: "ap-northeast-2"}
)

func minioConn(id string, sg *model.SourceGroup, accessType string, bucket string) model.ConnectionInfo {
	c := testConn(id, sg, "", "")
	c.OSAccessType = accessType
	c.OSEndpoint = "http://minio.example:9000"
	c.OSScanBucket = bucket
	return c
}

// stubMinIOEndpoint stands in for the endpoints of minio connections: a bucket
// in details is answered with it, any other one fails. It records the endpoint
// each bucket was asked at, and makes the secrets restore a no-op.
func stubMinIOEndpoint(t *testing.T, details map[string]*spider.S3BucketDetail) map[string]spider.S3Endpoint {
	t.Helper()

	origDetail, origSecrets := getS3EndpointBucketDetail, hydrateSecrets
	t.Cleanup(func() { getS3EndpointBucketDetail, hydrateSecrets = origDetail, origSecrets })
	hydrateSecrets = func(ci *model.ConnectionInfo) error {
		ci.OSAccessKeyId, ci.OSSecretAccessKey = "ak-"+ci.ID, "sk-"+ci.ID
		return nil
	}
	asked := map[string]spider.S3Endpoint{}
	getS3EndpointBucketDetail = func(e spider.S3Endpoint, bucket string, countObjects bool) (*spider.S3BucketDetail, error) {
		asked[bucket] = e
		d, has := details[bucket]
		if !has {
			return nil, errors.New("bucket '" + bucket + "' was not found at " + e.Endpoint)
		}
		out := *d
		out.Name = bucket
		out.ObjectsCounted = countObjects
		return &out, nil
	}
	return asked
}

func refinedStorageBody(t *testing.T, body []byte) storagemodel.SourceObjectStorageModel {
	t.Helper()

	var m storagemodel.SourceObjectStorageModel
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return m
}

// import/bucket collects every connection of a minio group at its own
// endpoint with its own keys and stores it where a CSP bucket is stored. An
// ssh-tunnel connection is listed as failed and the others go on; an empty
// os_access_type is direct, as import/objectstorage reads it.
func TestImportBucketSourceGroup_MinIO(t *testing.T) {
	openTestDB(t)
	createGroup(t, minioOnpremGroup, []model.ConnectionInfo{
		minioConn("m-direct", minioOnpremGroup, model.AccessTypeDirect, "photos"),
		minioConn("m-tunnel", minioOnpremGroup, model.AccessTypeSSHTunnel, "behind"),
		minioConn("m-unset", minioOnpremGroup, "", "logs"),
	})
	refreshed := recordRefreshCSP(t)
	asked := stubMinIOEndpoint(t, map[string]*spider.S3BucketDetail{
		"photos": {VersioningEnabled: true, Tags: map[string]string{"team": "a"}, TotalSizeBytes: 10, ObjectCount: 2,
			ItemsTried: 6, ItemsRead: 6},
		"logs": {ItemsTried: 6, ItemsRead: 6},
	})

	rec := groupRequest(t, minioOnpremGroup.ID, ImportBucketSourceGroup)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got := importResults(t, rec.Body.Bytes())
	want := map[string][]string{
		"m-direct": {"bucket:success"},
		"m-tunnel": {"bucket:failed"},
		"m-unset":  {"bucket:success"},
	}
	if s := kindStatuses(got); !reflect.DeepEqual(s, want) {
		t.Errorf("results = %v, want %v", s, want)
	}
	for _, r := range got {
		if r.ConnectionID == "m-tunnel" && !strings.Contains(r.Results[0].ErrorMessage, "use import/objectstorage") {
			t.Errorf("m-tunnel: error_message = %q, want the pointer to import/objectstorage", r.Results[0].ErrorMessage)
		}
	}
	if len(*refreshed) != 0 {
		t.Errorf("CSP collection ran for %v", *refreshed)
	}
	if _, has := asked["behind"]; has {
		t.Error("the bucket of the ssh-tunnel connection was read")
	}
	if rec, _ := dao.SavedDataInfoGet("m-tunnel"); rec != nil {
		t.Errorf("m-tunnel record = %#v, want none", rec)
	}
	wantEndpoint := spider.S3Endpoint{Endpoint: "minio.example:9000", AccessKey: "ak-m-direct", SecretKey: "sk-m-direct"}
	if e := asked["photos"]; e != wantEndpoint {
		t.Errorf("photos asked at %+v, want %+v", e, wantEndpoint)
	}

	data, err := doGetDataInfo("m-direct")
	if err != nil {
		t.Fatal(err)
	}
	if data.Address != "minio.example:9000" || len(data.Buckets) != 1 || !data.Buckets[0].Versioned {
		t.Errorf("data = %#v, want the endpoint as address and the versioned bucket", data)
	}

	m := refinedStorageBody(t, groupRequest(t, minioOnpremGroup.ID, GetBucketInfoSourceGroupRefined).Body.Bytes())
	if m.SourceObjectStorageModel.SourceCloud != nil {
		t.Errorf("sourceCloud = %#v, want none for an onprem provider", m.SourceObjectStorageModel.SourceCloud)
	}
	byName := map[string]storagemodel.SourceObjectStorageProperty{}
	for _, b := range m.SourceObjectStorageModel.SourceObjectStorages {
		byName[b.BucketName] = b
	}
	if len(byName) != 2 {
		t.Fatalf("buckets = %v, want photos and logs", byName)
	}
	p := byName["photos"]
	if !p.VersioningEnabled || p.Tags["team"] != "a" || p.ObjectCount != 2 || p.TotalSizeBytes != 10 {
		t.Errorf("photos = %+v, want versioning, the tag and the counts", p)
	}
}

// sourceCloud of a minio group is its provider and region, for the group and
// for each connection, and its buckets are not filtered by region.
func TestBucketRefined_MinIOSourceCloud(t *testing.T) {
	openTestDB(t)
	createGroup(t, minioAWSGroup, []model.ConnectionInfo{minioConn("m-aws", minioAWSGroup, model.AccessTypeDirect, "data")})
	asked := stubMinIOEndpoint(t, map[string]*spider.S3BucketDetail{"data": {ItemsTried: 6, ItemsRead: 6}})

	if rec := groupRequest(t, minioAWSGroup.ID, ImportBucketSourceGroup); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if e := asked["data"]; e.Endpoint != "minio.example:9000" || e.Region != "ap-northeast-2" || e.UseSSL {
		t.Errorf("asked at %+v, want os_endpoint over http, signed for ap-northeast-2", e)
	}

	want := &storagemodel.CloudProperty{Csp: "aws", Region: "ap-northeast-2"}
	group := refinedStorageBody(t, groupRequest(t, minioAWSGroup.ID, GetBucketInfoSourceGroupRefined).Body.Bytes())
	conn := refinedStorageBody(t, connRequest(t, http.MethodGet, minioAWSGroup.ID, "m-aws", GetBucketInfoRefined).Body.Bytes())
	for name, m := range map[string]storagemodel.SourceObjectStorageModel{"group": group, "connection": conn} {
		if sc := m.SourceObjectStorageModel.SourceCloud; !reflect.DeepEqual(sc, want) {
			t.Errorf("%s sourceCloud = %#v, want %#v", name, sc, want)
		}
		if b := m.SourceObjectStorageModel.SourceObjectStorages; len(b) != 1 || b[0].BucketName != "data" {
			t.Errorf("%s buckets = %+v, want data", name, b)
		}
	}

	records := []cspBucketRecord{{Region: "us-east-1"}, {Region: ""}}
	records[0].BucketName, records[1].BucketName = "other-region", "no-region"
	if got := groupBuckets(minioAWSGroup, records); len(got) != 2 {
		t.Errorf("groupBuckets = %+v, want both buckets kept", got)
	}
	if got := storageSourceCloud(minioOnpremGroup, "us-east-1"); got != nil {
		t.Errorf("onprem sourceCloud = %#v, want nil", got)
	}
	noRegion := *minioAWSGroup
	noRegion.ProviderName, noRegion.RegionName = " KT ", ""
	if got := storageSourceCloud(&noRegion, ""); !reflect.DeepEqual(got, &storagemodel.CloudProperty{Csp: "kt"}) {
		t.Errorf("kt sourceCloud = %#v, want kt with no region", got)
	}
}

// A minio bucket that could not be read is stored as failed and left out of
// refined, and one whose os_scan_bucket changed after the import is no longer
// given as the connection's bucket.
func TestBucketRefined_MinIOFailedAndStale(t *testing.T) {
	openTestDB(t)
	createGroup(t, minioOnpremGroup, []model.ConnectionInfo{
		minioConn("m-ok", minioOnpremGroup, model.AccessTypeDirect, "ok"),
		minioConn("m-gone", minioOnpremGroup, model.AccessTypeDirect, "gone"),
	})
	stubMinIOEndpoint(t, map[string]*spider.S3BucketDetail{"ok": {ItemsTried: 6, ItemsRead: 6}})

	rec := groupRequest(t, minioOnpremGroup.ID, ImportBucketSourceGroup)
	if s := kindStatuses(importResults(t, rec.Body.Bytes())); !reflect.DeepEqual(s,
		map[string][]string{"m-ok": {"bucket:success"}, "m-gone": {"bucket:failed"}}) {
		t.Errorf("results = %v", s)
	}
	if saved, _ := dao.SavedDataInfoGet("m-gone"); saved == nil || saved.Status != model.ConnectionInfoStatusFailed {
		t.Errorf("m-gone record = %#v, want failed", saved)
	}
	if _, err := doGetRefinedBucket("m-gone"); !errors.Is(err, errBucketCollectFailed) {
		t.Errorf("m-gone refined err = %v, want collect failed", err)
	}

	if err := db.DB.Model(&model.ConnectionInfo{}).Where("id = ?", "m-ok").Update("os_scan_bucket", "renamed").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := doGetRefinedBucket("m-ok"); !errors.Is(err, errBucketStale) {
		t.Errorf("m-ok refined err = %v, want stale", err)
	}
	m := refinedStorageBody(t, groupRequest(t, minioOnpremGroup.ID, GetBucketInfoSourceGroupRefined).Body.Bytes())
	if b := m.SourceObjectStorageModel.SourceObjectStorages; len(b) != 0 {
		t.Errorf("group buckets = %+v, want none", b)
	}
}

// import/bucket refuses a group that is neither csp nor minio, without
// collecting anything.
func TestImportBucketSourceGroup_OtherTypesRefused(t *testing.T) {
	for _, sg := range []*model.SourceGroup{onpremGroup, fsGroup, dbGroup} {
		t.Run(sg.Type, func(t *testing.T) {
			openTestDB(t)
			createGroup(t, sg, []model.ConnectionInfo{testConn(sg.Type+"-conn", sg, "", "192.0.2.10")})
			refreshed := recordRefreshCSP(t)
			asked := stubMinIOEndpoint(t, nil)

			rec := groupRequest(t, sg.ID, ImportBucketSourceGroup)
			want := "import/bucket collects the object_storage connections of a csp source group and the" +
				" connections of a minio source group; the source group type is '" + sg.Type + "'"
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
				t.Errorf("status = %d, body = %s, want 400 with %q", rec.Code, rec.Body.String(), want)
			}
			if len(*refreshed) != 0 || len(asked) != 0 {
				t.Errorf("a refused group was collected: csp %v, endpoint %v", *refreshed, asked)
			}
		})
	}
}

// import/bucket and import/objectstorage keep their results in tables of
// their own, so one does not overwrite the other on the same connection.
func TestImportBucketSourceGroup_KeepsObjectStorageResult(t *testing.T) {
	openTestDB(t)
	createGroup(t, minioOnpremGroup, []model.ConnectionInfo{minioConn("m-both", minioOnpremGroup, model.AccessTypeDirect, "both")})
	stubMinIOEndpoint(t, map[string]*spider.S3BucketDetail{"both": {ItemsTried: 6, ItemsRead: 6}})
	osRow := &model.SavedObjectStorageInfo{ConnectionID: "m-both", Bucket: "both", OSData: `{"bucket":"both"}`,
		Status: model.SavedObjectStorageInfoStatusSuccess}
	if _, err := dao.SavedObjectStorageInfoRegister(osRow); err != nil {
		t.Fatal(err)
	}

	if rec := groupRequest(t, minioOnpremGroup.ID, ImportBucketSourceGroup); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got, err := dao.SavedObjectStorageInfoGet("m-both")
	if err != nil {
		t.Fatal(err)
	}
	if got.OSData != `{"bucket":"both"}` || got.Status != model.SavedObjectStorageInfoStatusSuccess {
		t.Errorf("objectstorage row = %#v, want it untouched", got)
	}
	if saved, _ := dao.SavedDataInfoGet("m-both"); saved == nil || saved.CSPData == "" {
		t.Errorf("bucket record = %#v, want the bucket stored", saved)
	}
}

// import/data after import/bucket on a direct minio connection is refused
// before it touches the data record, so the bucket stays stored and refined
// keeps giving it. An ssh-tunnel connection still goes to the agent, and its
// record is not judged as a bucket's.
func TestImportData_KeepsMinIOBucket(t *testing.T) {
	openTestDB(t)
	tunnel := minioConn("m-tunnel", minioOnpremGroup, model.AccessTypeSSHTunnel, "behind")
	tunnel.IPAddress = "192.0.2.10"
	createGroup(t, minioOnpremGroup, []model.ConnectionInfo{
		minioConn("m-direct", minioOnpremGroup, model.AccessTypeDirect, "b1"),
		minioConn("m-unset", minioOnpremGroup, "", "b2"),
		tunnel,
	})
	stubMinIOEndpoint(t, map[string]*spider.S3BucketDetail{
		"b1": {VersioningEnabled: true, ItemsTried: 6, ItemsRead: 6},
		"b2": {ItemsTried: 6, ItemsRead: 6},
	})
	if rec := groupRequest(t, minioOnpremGroup.ID, ImportBucketSourceGroup); rec.Code != http.StatusOK {
		t.Fatalf("import/bucket: %d %s", rec.Code, rec.Body.String())
	}
	before := map[string]model.SavedDataInfo{}
	for _, id := range []string{"m-direct", "m-unset"} {
		saved, err := dao.SavedDataInfoGet(id)
		if err != nil {
			t.Fatal(err)
		}
		before[id] = *saved
	}
	calls := stubSealedSecrets(t)
	wantBucket := map[string]string{"m-direct": "b1", "m-unset": "b2"}

	for _, id := range []string{"m-direct", "m-unset"} {
		if _, err := doImportData(id); !errors.Is(err, ErrAgentNotApplicable) {
			t.Errorf("%s: import/data err = %v, want ErrAgentNotApplicable", id, err)
		}
		saved, _ := dao.SavedDataInfoGet(id)
		if saved == nil || saved.Status != model.ConnectionInfoStatusSuccess || saved.CSPData != before[id].CSPData ||
			saved.DataData != before[id].DataData {
			t.Errorf("%s: record = %#v, want it as import/bucket stored it", id, saved)
		}
		if p, err := doGetRefinedBucket(id); err != nil || p.BucketName != wantBucket[id] {
			t.Errorf("%s: refined = %+v, %v; want bucket %s", id, p, err, wantBucket[id])
		}
	}
	if *calls != 0 {
		t.Errorf("agent calls = %d before the group import, want none", *calls)
	}

	rec := groupRequest(t, minioOnpremGroup.ID, ImportDataSourceGroup)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "openbao: sealed") {
		t.Errorf("group import/data: %d %s, want only the ssh-tunnel connection tried", rec.Code, rec.Body.String())
	}
	if *calls != 1 {
		t.Errorf("agent calls = %d, want 1 (the ssh-tunnel connection)", *calls)
	}
	if saved, _ := dao.SavedDataInfoGet("m-tunnel"); saved == nil || saved.Status != model.ConnectionInfoStatusFailed {
		t.Errorf("m-tunnel record = %#v, want the failed agent import", saved)
	}
	if _, err := doGetRefinedBucket("m-tunnel"); !errors.Is(err, errBucketNotCollected) {
		t.Errorf("m-tunnel refined err = %v, want not collected: its record is the agent's", err)
	}

	m := refinedStorageBody(t, groupRequest(t, minioOnpremGroup.ID, GetBucketInfoSourceGroupRefined).Body.Bytes())
	names := map[string]bool{}
	for _, b := range m.SourceObjectStorageModel.SourceObjectStorages {
		names[b.BucketName] = true
	}
	if len(names) != 2 || !names["b1"] || !names["b2"] {
		t.Errorf("group refined buckets = %v, want b1 and b2", names)
	}
}
