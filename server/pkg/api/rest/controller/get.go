package controller

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/cloud-barista/cm-honeybee/agent/pkg/api/rest/model/onprem/data"
	"github.com/cloud-barista/cm-honeybee/agent/pkg/api/rest/model/onprem/infra"
	"github.com/cloud-barista/cm-honeybee/agent/pkg/api/rest/model/onprem/kubernetes"
	"github.com/cloud-barista/cm-honeybee/agent/pkg/api/rest/model/onprem/software"
	"github.com/cloud-barista/cm-honeybee/server/dao"
	"github.com/cloud-barista/cm-honeybee/server/pkg/api/rest/common"
	"github.com/cloud-barista/cm-honeybee/server/pkg/api/rest/model"
	"github.com/jollaman999/utils/logger"
	"github.com/labstack/echo/v4"
)

// errBucketHasNoInfra answers GET infra of a csp bucket the way an uncollected
// connection is answered: a bucket is no server, its information is under data
// and bucket/refined.
func errBucketHasNoInfra(connID string) error {
	return errors.New("Failed to get information of the infra." +
		" A csp object_storage connection has no infra; see GET .../data or .../bucket/refined." +
		" (ConnectionID = " + connID + ")")
}

func doGetInfraInfo(connID string) (*infra.Infra, error) {
	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return nil, err
	}

	savedInfraInfo, err := dao.SavedInfraInfoGet(connectionInfo.ID)
	if err != nil {
		errMsg := "Failed to get information of the infra." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}
	var infraInfo infra.Infra
	// InfraData holds the agent-collected data. It is empty for a CSP source that
	// has not been imported via the agent yet - in that case only the CSP section
	// below is populated.
	if strings.TrimSpace(savedInfraInfo.InfraData) != "" {
		err = json.Unmarshal([]byte(savedInfraInfo.InfraData), &infraInfo)
		if err != nil {
			errMsg := "Error occurred while parsing infra information." +
				" (ConnectionID = " + connectionInfo.ID + ")"
			logger.Println(logger.ERROR, false, errMsg)
			return nil, errors.New(errMsg)
		}
	}

	// CSPData holds the provider-side VM info (cb-spider), stored separately so
	// the agent import does not overwrite it. Surface it under the "csp" section.
	if strings.TrimSpace(savedInfraInfo.CSPData) != "" {
		var cspInfo infra.CSPInfo
		if err := json.Unmarshal([]byte(savedInfraInfo.CSPData), &cspInfo); err != nil {
			errMsg := "Error occurred while parsing CSP information." +
				" (ConnectionID = " + connectionInfo.ID + ")"
			logger.Println(logger.ERROR, false, errMsg)
			return nil, errors.New(errMsg)
		}
		infraInfo.CSP = &cspInfo
	}

	return &infraInfo, nil
}

func doGetSoftwareInfo(connID string) (*software.Software, error) {
	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return nil, err
	}

	savedSoftwareInfo, err := dao.SavedSoftwareInfoGet(connectionInfo.ID)
	if err != nil {
		errMsg := "Failed to get information of the software." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}
	var softwareInfo software.Software
	err = json.Unmarshal([]byte(savedSoftwareInfo.SoftwareData), &softwareInfo)
	if err != nil {
		errMsg := "Error occurred while parsing software information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	return &softwareInfo, nil
}

// doGetKubernetesInfo reads the stored kubernetes record of the connection as
// it was stored: the agent's kubernetes shape and, for a CSP-managed cluster,
// the csp section clusterInfoToK8s adds.
func doGetKubernetesInfo(connID string) (*model.CSPKubernetesRecord, error) {
	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return nil, err
	}

	savedKubernetesInfo, err := dao.SavedKubernetesInfoGet(connectionInfo.ID)
	if err != nil {
		errMsg := "Failed to get information of the kubernetes." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}
	var kubernetesInfo model.CSPKubernetesRecord
	err = json.Unmarshal([]byte(savedKubernetesInfo.KubernetesData), &kubernetesInfo)
	if err != nil {
		errMsg := "Error occurred while parsing kubernetes information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	return &kubernetesInfo, nil
}

func doGetHelmInfo(connID string) (*kubernetes.Helm, error) {
	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return nil, err
	}

	savedHelmInfo, err := dao.SavedHelmInfoGet(connectionInfo.ID)
	if err != nil {
		errMsg := "Failed to get information of the helm." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}
	var helmInfo kubernetes.Helm
	err = json.Unmarshal([]byte(savedHelmInfo.HelmData), &helmInfo)
	if err != nil {
		errMsg := "Error occurred while parsing helm information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	return &helmInfo, nil
}

// GetInfraInfo godoc
//
//	@ID				get-infra-info
//	@Summary		Get Infra Information
//	@Description	Get the infra information of the connection information. A csp object_storage connection has none and is answered as an uncollected connection; its bucket is under data and bucket/refined.
//	@Tags			[Get] Get source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Param			connId path string true "ID of the connection info."
//	@Success		200	{object}	infra.Infra				"Successfully get information of the infra."
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to get information of the infra."
//	@Router			/source_group/{sgId}/connection_info/{connId}/infra [get]
func GetInfraInfo(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	connID := c.Param("connId")
	if connID == "" {
		return common.ReturnErrorMsg(c, "Please provide the connId.")
	}

	sourceGroup, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}
	if isCSPBucket(sourceGroup, connectionInfo) {
		return common.ReturnErrorMsg(c, errBucketHasNoInfra(connID).Error())
	}

	infraInfo, err := doGetInfraInfo(connID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, *infraInfo, " ")
}

// GetInfraInfoSourceGroup godoc
//
//	@ID				get-infra-info-source-group
//	@Summary		Get Infra Information Source Group
//	@Description	Get the infra information for all connections in the source group. csp object_storage connections are left out; their buckets are under data and bucket/refined.
//	@Tags			[Get] Get source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Success		200	{object}	model.InfraInfoList		"Successfully get information of the infra."
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to get information of the infra."
//	@Router			/source_group/{sgId}/infra [get]
func GetInfraInfoSourceGroup(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	sourceGroup, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	list, err := dao.ConnectionInfoGetList(&model.ConnectionInfo{SourceGroupID: sgID}, 0, 0)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	var infraInfoList model.InfraInfoList

	for _, conn := range *list {
		// A csp bucket is no server. An import before v0.7.1 left an empty
		// infra record of it, which is not shown.
		if isCSPBucket(sourceGroup, &conn) {
			continue
		}
		infraInfo, err := doGetInfraInfo(conn.ID)
		if err != nil || infraInfo == nil {
			// Nothing collected for this connection yet (normal right after
			// registration) or unreadable - skip it; the error is logged in
			// doGetInfraInfo. Avoids dereferencing a nil result.
			continue
		}
		infraInfoList.Servers = append(infraInfoList.Servers, *infraInfo)
	}

	return c.JSONPretty(http.StatusOK, infraInfoList, " ")
}

// GetSoftwareInfo godoc
//
//	@ID				get-software-info
//	@Summary		Get Software Information
//	@Description	Get the software information of the connection information.
//	@Tags			[Get] Get source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Param			connId path string true "ID of the connection info."
//	@Success		200	{object}	software.Software		"Successfully get information of the software."
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to get information of the software."
//	@Router			/source_group/{sgId}/connection_info/{connId}/software [get]
func GetSoftwareInfo(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	connID := c.Param("connId")
	if connID == "" {
		return common.ReturnErrorMsg(c, "Please provide the connId.")
	}

	_, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	softwareInfo, err := doGetSoftwareInfo(connID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, softwareInfo, " ")
}

// GetSoftwareInfoSourceGroup godoc
//
//	@ID				get-software-info-source-group
//	@Summary		Get Software Information Source Group
//	@Description	Get the software information for all connections in the source group.
//	@Tags			[Get] Get source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Success		200	{object}	model.SoftwareInfoList	"Successfully get information of the software."
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to get information of the software."
//	@Router			/source_group/{sgId}/software [get]
func GetSoftwareInfoSourceGroup(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	_, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	list, err := dao.ConnectionInfoGetList(&model.ConnectionInfo{SourceGroupID: sgID}, 0, 0)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	var softwareInfoList model.SoftwareInfoList

	for _, conn := range *list {
		softwareInfo, err := doGetSoftwareInfo(conn.ID)
		if err != nil || softwareInfo == nil {
			continue // not collected yet / unreadable - skip (logged in doGetSoftwareInfo)
		}
		softwareInfoList.Servers = append(softwareInfoList.Servers, *softwareInfo)
	}

	return c.JSONPretty(http.StatusOK, softwareInfoList, " ")
}

// GetKubernetesInfo godoc
//
//	@ID				get-kubernetes-info
//	@Summary		Get Kubernetes Information
//	@Description	Get the kubernetes information of the connection information. A CSP-managed cluster also carries a csp section with the cluster's system ID, status, creation time and node groups.
//	@Tags			[Get] Get source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Param			connId path string true "ID of the connection info."
//	@Success		200	{object}	model.CSPKubernetesRecord		"Successfully get information of the kubernetes."
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to get information of the kubernetes."
//	@Router			/source_group/{sgId}/connection_info/{connId}/kubernetes [get]
func GetKubernetesInfo(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	connID := c.Param("connId")
	if connID == "" {
		return common.ReturnErrorMsg(c, "Please provide the connId.")
	}

	_, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	kubernetesInfo, err := doGetKubernetesInfo(connID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, kubernetesInfo, " ")
}

// GetKubernetesInfoSourceGroup godoc
//
//	@ID				get-kubernetes-info-source-group
//	@Summary		Get Kubernetes Information Source Group
//	@Description	Get the kubernetes information for all connections in the source group. A CSP-managed cluster also carries a csp section with the cluster's system ID, status, creation time and node groups.
//	@Tags			[Get] Get source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Success		200	{object}	model.KubernetesInfoList	"Successfully get information of the kubernetes."
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to get information of the kubernetes."
//	@Router		/source_group/{sgId}/kubernetes [get]
func GetKubernetesInfoSourceGroup(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	_, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	list, err := dao.ConnectionInfoGetList(&model.ConnectionInfo{SourceGroupID: sgID}, 0, 0)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	var kubernetesInfoList model.KubernetesInfoList

	for _, conn := range *list {
		kubernetesInfo, err := doGetKubernetesInfo(conn.ID)
		if err != nil || kubernetesInfo == nil {
			continue // not collected yet / unreadable - skip (logged in doGetKubernetesInfo)
		}
		kubernetesInfoList.Servers = append(kubernetesInfoList.Servers, *kubernetesInfo)
	}

	return c.JSONPretty(http.StatusOK, kubernetesInfoList, " ")
}

// GetHelmInfo godoc
//
//	@ID				get-helm-info
//	@Summary		Get Helm Information
//	@Description	Get the helm information of the connection information.
//	@Tags			[Get] Get source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Param			connId path string true "ID of the connection info."
//	@Success		200	{object}	kubernetes.Helm		"Successfully get information of the kubernetes."
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to get information of the kubernetes."
//	@Router			/source_group/{sgId}/connection_info/{connId}/helm [get]
func GetHelmInfo(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	connID := c.Param("connId")
	if connID == "" {
		return common.ReturnErrorMsg(c, "Please provide the connId.")
	}

	_, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	helmInfo, err := doGetHelmInfo(connID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, helmInfo, " ")
}

// GetHelmInfoSourceGroup godoc
//
//	@ID				get-helm-info-source-group
//	@Summary		Get helm Information Source Group
//	@Description	Get the helm information for all connections in the source group.
//	@Tags			[Get] Get source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Success		200	{object}	model.HelmInfoList	"Successfully get information of the helm."
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to get information of the helm."
//	@Router		/source_group/{sgId}/helm [get]
func GetHelmInfoSourceGroup(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	_, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	list, err := dao.ConnectionInfoGetList(&model.ConnectionInfo{SourceGroupID: sgID}, 0, 0)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	var helmInfoList model.HelmInfoList

	for _, conn := range *list {
		helmInfo, err := doGetHelmInfo(conn.ID)
		if err != nil || helmInfo == nil {
			continue // not collected yet / unreadable - skip (logged in doGetHelmInfo)
		}
		helmInfoList.Servers = append(helmInfoList.Servers, *helmInfo)
	}

	return c.JSONPretty(http.StatusOK, helmInfoList, " ")
}

func doGetDataInfo(connID string) (*data.MinIOData, error) {
	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return nil, err
	}

	savedDataInfo, err := dao.SavedDataInfoGet(connectionInfo.ID)
	if err != nil {
		errMsg := "Failed to get information of the data." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}
	// The record holds data.DataInfo ({"minio": {...}}), as returned by the
	// agent's /data and built by bucketToData for CSP buckets.
	var dataInfo data.DataInfo
	err = json.Unmarshal([]byte(savedDataInfo.DataData), &dataInfo)
	if err != nil {
		errMsg := "Error occurred while parsing data information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}
	if dataInfo.MinIO == nil {
		return &data.MinIOData{}, nil
	}

	return dataInfo.MinIO, nil
}

// GetDataInfo godoc
//
//	@ID				get-data-info
//	@Summary		Get Data Information
//	@Description	Get the data information of the connection information.
//	@Tags			[Get] Get source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Param			connId path string true "ID of the connection info."
//	@Success		200	{object}	data.MinIOData		"Successfully get information of the data."
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to get information of the data."
//	@Router			/source_group/{sgId}/connection_info/{connId}/data [get]
func GetDataInfo(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	connID := c.Param("connId")
	if connID == "" {
		return common.ReturnErrorMsg(c, "Please provide the connId.")
	}

	_, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	dataInfo, err := doGetDataInfo(connID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, dataInfo, " ")
}

// GetDataInfoSourceGroup godoc
//
//	@ID				get-data-info-source-group
//	@Summary		Get Data Information Source Group
//	@Description	Get the data information for all connections in the source group.
//	@Tags			[Get] Get source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Success		200	{object}	model.DataInfoList	"Successfully get information of the data."
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to get information of the data."
//	@Router			/source_group/{sgId}/data [get]
func GetDataInfoSourceGroup(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	_, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	list, err := dao.ConnectionInfoGetList(&model.ConnectionInfo{SourceGroupID: sgID}, 0, 0)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	var dataInfoList model.DataInfoList

	for _, conn := range *list {
		dataInfo, err := doGetDataInfo(conn.ID)
		if err != nil || dataInfo == nil {
			continue // not collected yet / unreadable - skip (logged in doGetDataInfo)
		}
		dataInfoList.MinIOData = append(dataInfoList.MinIOData, *dataInfo)
	}

	return c.JSONPretty(http.StatusOK, dataInfoList, " ")
}
