package controller

import (
	"errors"
	serverCommon "github.com/cloud-barista/cm-honeybee/server/common"
	"github.com/cloud-barista/cm-honeybee/server/dao"
	"github.com/cloud-barista/cm-honeybee/server/lib/ssh"
	"github.com/cloud-barista/cm-honeybee/server/pkg/api/rest/common"
	"github.com/cloud-barista/cm-honeybee/server/pkg/api/rest/model"
	"github.com/jollaman999/utils/logger"
	"github.com/labstack/echo/v4"
	"net/http"
	"strconv"
	"time"
)

// ErrOnpremK8sAgent is returned when an agent-backed import is asked for an
// on-prem Kubernetes connection. Such a connection is registered by its
// kubeconfig and has no SSH host, so there is no in-guest agent to query.
// Group imports skip these connections instead of failing the whole group.
var ErrOnpremK8sAgent = errors.New("agent-based collection is not applicable to on-prem k8s connections")

// isOnpremK8s reports whether this connection is an on-prem Kubernetes cluster,
// which is reached through its kubeconfig rather than through the agent.
func isOnpremK8s(sourceGroup *model.SourceGroup, connectionInfo *model.ConnectionInfo) bool {
	return serverCommon.IsOnpremType(sourceGroup.Type) &&
		connectionInfo.ResourceType == serverCommon.ResourceTypeK8s
}

// checkAgentImportable rejects connections that cannot be collected through the
// agent, before an import writes an "importing" record it would never finish.
// Rejecting here also keeps a failed SSH attempt from marking the records the
// CSP collection wrote for a non-VM connection as failed.
func checkAgentImportable(connectionInfo *model.ConnectionInfo) error {
	sourceGroup, err := dao.SourceGroupGet(connectionInfo.SourceGroupID)
	if err != nil {
		return err
	}

	return agentNotApplicable(sourceGroup, connectionInfo)
}

// logImportStep records how long one step of an import took. Import latency is
// dominated by the agent call over SSH, so the steps are timed individually to
// show where the time actually goes when a source is slow. detail carries
// step-specific context (a payload size) and may be empty.
func logImportStep(kind string, connID string, step string, start time.Time, detail string) {
	msg := "IMPORT TIMING: " + kind + ": " + step + " took " +
		time.Since(start).Round(time.Millisecond).String()
	if detail != "" {
		msg += " (" + detail + ")"
	}

	logger.Println(logger.INFO, false, msg+" (ConnectionID="+connID+")")
}

// importInfraOptions are the request options of an infra import.
type importInfraOptions struct {
	// CountObjects walks every object of an object-storage bucket to report its
	// total size and object count. It can take long on a large bucket.
	CountObjects bool
}

// importInfraOptionsFrom reads the query options of an infra import.
func importInfraOptionsFrom(c echo.Context) (importInfraOptions, error) {
	opts := importInfraOptions{CountObjects: true}
	if v := c.QueryParam("count_objects"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return opts, errors.New("count_objects must be true or false")
		}
		opts.CountObjects = b
	}
	return opts, nil
}

// refreshCSP is refreshCSPConnection, kept in a variable so tests can stand in
// for the CSP driver.
var refreshCSP = refreshCSPConnection

// hydrateSecrets is hydrateConnectionSecrets, kept in a variable so tests can
// stand in for OpenBao.
var hydrateSecrets = hydrateConnectionSecrets

func doImportInfra(connID string, opts importInfraOptions) (*model.SavedInfraInfo, error) {
	total := time.Now()
	defer func() {
		logImportStep("infra", connID, "total", total, "")
	}()

	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return nil, err
	}

	sourceGroup, err := dao.SourceGroupGet(connectionInfo.SourceGroupID)
	if err != nil {
		return nil, err
	}

	if isOnpremK8s(sourceGroup, connectionInfo) {
		return nil, ErrOnpremK8sAgent
	}

	// A csp bucket keeps its status and result in SavedDataInfo. An infra
	// record of it would hold nothing and show as an empty server in GET infra.
	if isCSPBucket(sourceGroup, connectionInfo) {
		if err := collectCSPResourceOf(sourceGroup, connectionInfo, opts); err != nil {
			return nil, err
		}
		return &model.SavedInfraInfo{ConnectionID: connectionInfo.ID, Status: model.ConnectionInfoStatusSuccess,
			SavedTime: time.Now()}, nil
	}

	oldSavedInfraInfo, _ := dao.SavedInfraInfoGet(connectionInfo.ID)

	if oldSavedInfraInfo == nil {
		savedInfraInfo := new(model.SavedInfraInfo)
		savedInfraInfo.ConnectionID = connectionInfo.ID
		savedInfraInfo.InfraData = ""
		savedInfraInfo.Status = "importing"
		savedInfraInfo.SavedTime = time.Now()
		savedInfraInfo, err = dao.SavedInfraInfoRegister(savedInfraInfo)
		if err != nil {
			errMsg := "Error occurred while getting infra information." +
				" (ConnectionID=" + connectionInfo.ID + ", Error=" + err.Error() + ")"
			logger.Println(logger.ERROR, false, errMsg)
			return nil, errors.New(errMsg)
		}
		oldSavedInfraInfo = savedInfraInfo
	}

	// For CSP sources, (re)collect the CSP-side VM info (csp_data) as part of the
	// import - mirroring the agent-side collection below. refreshCSPConnection
	// updates csp_data in place, separate from infra_data.
	if sourceGroup.Type == serverCommon.SourceGroupTypeCSP {
		if err := collectCSPResourceOf(sourceGroup, connectionInfo, opts); err != nil {
			oldSavedInfraInfo.Status = "failed"
			_ = dao.SavedInfraInfoUpdate(oldSavedInfraInfo)
			return nil, err
		}
		// Reload so the record carries the freshly-written csp_data (avoids the
		// stale in-memory copy overwriting it on the update below).
		oldSavedInfraInfo, _ = dao.SavedInfraInfoGet(connectionInfo.ID)

		// Without SSH access there is no in-guest agent to query; the CSP data is
		// the whole result, so finish here instead of failing on the agent call.
		if connectionInfo.IPAddress == "" {
			// Only a VM writes csp_data (and its status) into this record; for
			// other resources the collected result lives in its own table, so
			// mark the import finished here. The time is set on every import,
			// already successful or not, since it says when the result was taken.
			oldSavedInfraInfo.Status = model.ConnectionInfoStatusSuccess
			oldSavedInfraInfo.SavedTime = time.Now()
			if err := dao.SavedInfraInfoUpdate(oldSavedInfraInfo); err != nil {
				return nil, err
			}
			return oldSavedInfraInfo, nil
		}
	}

	if err := hydrateSecrets(connectionInfo); err != nil {
		oldSavedInfraInfo.Status = "failed"
		_ = dao.SavedInfraInfoUpdate(oldSavedInfraInfo)
		return nil, err
	}
	s := &ssh.SSH{}
	fetchStart := time.Now()
	data, err := s.SendGetRequestToAgent(*connectionInfo, "/infra")
	logImportStep("infra", connectionInfo.ID, "agent fetch", fetchStart, strconv.Itoa(len(data))+" bytes")
	if err != nil {
		oldSavedInfraInfo.Status = "failed"
		_ = dao.SavedInfraInfoUpdate(oldSavedInfraInfo)
		errMsg := "Error occurred while getting infra information." +
			" (ConnectionID=" + connectionInfo.ID + ", Error=" + err.Error() + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	oldSavedInfraInfo.InfraData = data
	oldSavedInfraInfo.Status = "success"
	oldSavedInfraInfo.SavedTime = time.Now()
	err = dao.SavedInfraInfoUpdate(oldSavedInfraInfo)
	if err != nil {
		errMsg := "Error occurred while getting infra information." +
			" (ConnectionID=" + connectionInfo.ID + ", Error=" + err.Error() + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	return oldSavedInfraInfo, nil
}

// collectCSPResourceOf collects the CSP resource of the connection into the
// table its resource_type keeps it in. connection_status follows the
// collection as well as the reachability check of registration and refresh: a
// resource that can be found but not read is not a working connection.
func collectCSPResourceOf(sourceGroup *model.SourceGroup, connectionInfo *model.ConnectionInfo, opts importInfraOptions) error {
	refreshErr := refreshCSP(sourceGroup, connectionInfo, opts)
	if err := updateCSPConnectionStatus(connectionInfo.ID, refreshErr); err != nil {
		logger.Println(logger.ERROR, false, "Error occurred while updating the connection status."+
			" (ConnectionID="+connectionInfo.ID+", Error="+err.Error()+")")
	}
	if refreshErr == nil {
		return nil
	}

	// The resource's own table still holds the last success otherwise, and
	// refined would go on reading it as current.
	if err := markCSPResourceFailed(connectionInfo); err != nil {
		logger.Println(logger.ERROR, false, "Error occurred while marking the CSP resource as failed."+
			" (ConnectionID="+connectionInfo.ID+", Error="+err.Error()+")")
	}
	errMsg := "Error occurred while getting CSP infra information." +
		" (ConnectionID=" + connectionInfo.ID + ", Error=" + refreshErr.Error() + ")"
	logger.Println(logger.ERROR, false, errMsg)
	return errors.New(errMsg)
}

func doImportSoftware(connID string, showDefaultPackages bool) (*model.SavedSoftwareInfo, error) {
	total := time.Now()
	defer func() {
		logImportStep("software", connID, "total", total, "")
	}()

	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return nil, err
	}

	if err := checkAgentImportable(connectionInfo); err != nil {
		return nil, err
	}

	oldSavedSoftwareInfo, _ := dao.SavedSoftwareInfoGet(connectionInfo.ID)

	if oldSavedSoftwareInfo == nil {
		savedSoftwareInfo := new(model.SavedSoftwareInfo)
		savedSoftwareInfo.ConnectionID = connectionInfo.ID
		savedSoftwareInfo.SoftwareData = ""
		savedSoftwareInfo.Status = "importing"
		savedSoftwareInfo.SavedTime = time.Now()
		savedSoftwareInfo, err = dao.SavedSoftwareInfoRegister(savedSoftwareInfo)
		if err != nil {
			errMsg := "Error occurred while getting software information." +
				" (ConnectionID = " + connectionInfo.ID + ")"
			logger.Println(logger.ERROR, false, errMsg)
			return nil, errors.New(errMsg)
		}
		oldSavedSoftwareInfo = savedSoftwareInfo
	}

	if err := hydrateSecrets(connectionInfo); err != nil {
		oldSavedSoftwareInfo.Status = "failed"
		_ = dao.SavedSoftwareInfoUpdate(oldSavedSoftwareInfo)
		return nil, err
	}
	s := &ssh.SSH{}
	fetchStart := time.Now()
	data, err := s.SendGetRequestToAgent(*connectionInfo, "/software?show_default_packages="+strconv.FormatBool(showDefaultPackages))
	logImportStep("software", connectionInfo.ID, "agent fetch", fetchStart, strconv.Itoa(len(data))+" bytes")
	if err != nil {
		oldSavedSoftwareInfo.Status = "failed"
		_ = dao.SavedSoftwareInfoUpdate(oldSavedSoftwareInfo)
		errMsg := "Error occurred while getting software information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	oldSavedSoftwareInfo.SoftwareData = data
	oldSavedSoftwareInfo.Status = "success"
	oldSavedSoftwareInfo.SavedTime = time.Now()
	err = dao.SavedSoftwareInfoUpdate(oldSavedSoftwareInfo)
	if err != nil {
		errMsg := "Error occurred while saving the software information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	return oldSavedSoftwareInfo, nil
}

func doImportKubernetes(connID string) (*model.SavedKubernetesInfo, error) {
	total := time.Now()
	defer func() {
		logImportStep("kubernetes", connID, "total", total, "")
	}()

	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return nil, err
	}

	if err := checkAgentImportable(connectionInfo); err != nil {
		return nil, err
	}

	oldSavedKubernetesInfo, _ := dao.SavedKubernetesInfoGet(connectionInfo.ID)

	if oldSavedKubernetesInfo == nil {
		savedKubernetesInfo := new(model.SavedKubernetesInfo)
		savedKubernetesInfo.ConnectionID = connectionInfo.ID
		savedKubernetesInfo.KubernetesData = ""
		savedKubernetesInfo.Status = "importing"
		savedKubernetesInfo.SavedTime = time.Now()
		savedKubernetesInfo, err = dao.SavedKubernetesInfoRegister(savedKubernetesInfo)
		if err != nil {
			errMsg := "Error occurred while getting kubernetes information." +
				" (ConnectionID = " + connectionInfo.ID + ")"
			logger.Println(logger.ERROR, false, errMsg)
			return nil, errors.New(errMsg)
		}
		oldSavedKubernetesInfo = savedKubernetesInfo
	}

	if err := hydrateSecrets(connectionInfo); err != nil {
		oldSavedKubernetesInfo.Status = "failed"
		_ = dao.SavedKubernetesInfoUpdate(oldSavedKubernetesInfo)
		return nil, err
	}
	s := &ssh.SSH{}
	fetchStart := time.Now()
	data, err := s.SendGetRequestToAgent(*connectionInfo, "/kubernetes")
	logImportStep("kubernetes", connectionInfo.ID, "agent fetch", fetchStart, strconv.Itoa(len(data))+" bytes")
	if err != nil {
		oldSavedKubernetesInfo.Status = "failed"
		_ = dao.SavedKubernetesInfoUpdate(oldSavedKubernetesInfo)
		errMsg := "Error occurred while getting kubernetes information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	oldSavedKubernetesInfo.KubernetesData = data
	oldSavedKubernetesInfo.Status = "success"
	oldSavedKubernetesInfo.SavedTime = time.Now()
	err = dao.SavedKubernetesInfoUpdate(oldSavedKubernetesInfo)
	if err != nil {
		errMsg := "Error occurred while saving the kubernetes information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	return oldSavedKubernetesInfo, nil
}

func doImportHelm(connID string) (*model.SavedHelmInfo, error) {
	total := time.Now()
	defer func() {
		logImportStep("helm", connID, "total", total, "")
	}()

	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return nil, err
	}

	if err := checkAgentImportable(connectionInfo); err != nil {
		return nil, err
	}

	oldSavedHelmInfo, _ := dao.SavedHelmInfoGet(connectionInfo.ID)

	if oldSavedHelmInfo == nil {
		savedHelmInfo := new(model.SavedHelmInfo)
		savedHelmInfo.ConnectionID = connectionInfo.ID
		savedHelmInfo.HelmData = ""
		savedHelmInfo.Status = "importing"
		savedHelmInfo.SavedTime = time.Now()
		savedHelmInfo, err = dao.SavedHelmInfoRegister(savedHelmInfo)
		if err != nil {
			errMsg := "Error occurred while getting helm information." +
				" (ConnectionID = " + connectionInfo.ID + ")"
			logger.Println(logger.ERROR, false, errMsg)
			return nil, errors.New(errMsg)
		}
		oldSavedHelmInfo = savedHelmInfo
	}

	if err := hydrateSecrets(connectionInfo); err != nil {
		oldSavedHelmInfo.Status = "failed"
		_ = dao.SavedHelmInfoUpdate(oldSavedHelmInfo)
		return nil, err
	}
	s := &ssh.SSH{}
	fetchStart := time.Now()
	data, err := s.SendGetRequestToAgent(*connectionInfo, "/helm")
	logImportStep("helm", connectionInfo.ID, "agent fetch", fetchStart, strconv.Itoa(len(data))+" bytes")
	if err != nil {
		oldSavedHelmInfo.Status = "failed"
		_ = dao.SavedHelmInfoUpdate(oldSavedHelmInfo)
		errMsg := "Error occurred while getting helm information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	oldSavedHelmInfo.HelmData = data
	oldSavedHelmInfo.Status = "success"
	oldSavedHelmInfo.SavedTime = time.Now()
	err = dao.SavedHelmInfoUpdate(oldSavedHelmInfo)
	if err != nil {
		errMsg := "Error occurred while saving the helm information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	return oldSavedHelmInfo, nil
}

func doImportData(connID string) (*model.SavedDataInfo, error) {
	total := time.Now()
	defer func() {
		logImportStep("data", connID, "total", total, "")
	}()

	connectionInfo, err := dao.ConnectionInfoGet(connID)
	if err != nil {
		return nil, err
	}

	if err := checkAgentImportable(connectionInfo); err != nil {
		return nil, err
	}

	oldSavedDataInfo, _ := dao.SavedDataInfoGet(connectionInfo.ID)

	if oldSavedDataInfo == nil {
		savedDataInfo := new(model.SavedDataInfo)
		savedDataInfo.ConnectionID = connectionInfo.ID
		savedDataInfo.DataData = ""
		savedDataInfo.Status = "importing"
		savedDataInfo.SavedTime = time.Now()
		savedDataInfo, err = dao.SavedDataInfoRegister(savedDataInfo)
		if err != nil {
			errMsg := "Error occurred while getting data information." +
				" (ConnectionID = " + connectionInfo.ID + ")"
			logger.Println(logger.ERROR, false, errMsg)
			return nil, errors.New(errMsg)
		}
		oldSavedDataInfo = savedDataInfo
	}

	if err := hydrateSecrets(connectionInfo); err != nil {
		oldSavedDataInfo.Status = "failed"
		_ = dao.SavedDataInfoUpdate(oldSavedDataInfo)
		return nil, err
	}
	s := &ssh.SSH{}
	fetchStart := time.Now()
	data, err := s.SendGetRequestToAgent(*connectionInfo, "/data")
	logImportStep("data", connectionInfo.ID, "agent fetch", fetchStart, strconv.Itoa(len(data))+" bytes")
	if err != nil {
		oldSavedDataInfo.Status = "failed"
		_ = dao.SavedDataInfoUpdate(oldSavedDataInfo)
		errMsg := "Error occurred while getting data information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	oldSavedDataInfo.DataData = data
	oldSavedDataInfo.Status = "success"
	oldSavedDataInfo.SavedTime = time.Now()
	err = dao.SavedDataInfoUpdate(oldSavedDataInfo)
	if err != nil {
		errMsg := "Error occurred while saving the data information." +
			" (ConnectionID = " + connectionInfo.ID + ")"
		logger.Println(logger.ERROR, false, errMsg)
		return nil, errors.New(errMsg)
	}

	return oldSavedDataInfo, nil
}

// ImportInfra godoc
//
//	@ID				import-infra
//	@Summary		Import Infra
//	@Description	Import the infra information.
//	@Tags			[Import] Import source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Param			connId path string true "ID of the connection info."
//	@Param			count_objects query bool false "For an object-storage connection, count the bucket's objects and total size by listing every object. Default true."
//	@Success		200	{object}	model.SavedInfraInfo	"Successfully saved the infra information"
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to save the infra information"
//	@Router			/source_group/{sgId}/connection_info/{connId}/import/infra [post]
func ImportInfra(c echo.Context) error {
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

	opts, err := importInfraOptionsFrom(c)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	savedInfraInfo, err := doImportInfra(connID, opts)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, savedInfraInfo, " ")
}

// ImportInfraSourceGroup godoc
//
//	@ID				import-infra-source-group
//	@Summary		Import Infra Source Group
//	@Description	Import infra information for all connections in the source group. On a csp group the object_storage connections are left out; import/bucket collects them. A connection that fails is listed with status failed and does not stop the others; the request fails only when every connection fails.
//	@Tags		[Import] Import source info
//	@Accept		json
//	@Produce		json
//	@Param		sgId path string true "ID of the source group."
//	@Param		count_objects query bool false "Not used since buckets are left out (see import/bucket); still checked to be true or false."
//	@Success		200	{object}	[]model.SavedInfraInfo	"Successfully saved the infra information"
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to save the infra information"
//	@Router		/source_group/{sgId}/import/infra [post]
func ImportInfraSourceGroup(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	sourceGroup, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	opts, err := importInfraOptionsFrom(c)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	list, err := dao.ConnectionInfoGetList(&model.ConnectionInfo{SourceGroupID: sgID}, 0, 0)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	savedInfraInfoList, err := importInfraGroup(sourceGroup, *list, opts)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, savedInfraInfoList, " ")
}

// importInfraGroup collects the infra of every connection of the group. A
// connection that fails is listed with status failed and the rest go on; the
// import fails only when no connection could be collected.
func importInfraGroup(sourceGroup *model.SourceGroup, conns []model.ConnectionInfo,
	opts importInfraOptions) ([]model.SavedInfraInfo, error) {
	return importEach(infraImportTargets(sourceGroup, conns), func(connID string) (*model.SavedInfraInfo, error) {
		return doImportInfra(connID, opts)
	}, failedSavedInfraInfo)
}

// ImportSoftware godoc
//
//	@ID				import-software
//	@Summary		Import software
//	@Description	Import the software information.
//	@Tags			[Import] Import source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Param			connId path string true "ID of the connection info."
//	@Param			show_default_packages query bool false "Enable for show all packages include default packages. (Default: false)"
//	@Success		200	{object}	model.SavedSoftwareInfo	"Successfully saved the software information"
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to save the software information"
//	@Router		/source_group/{sgId}/connection_info/{connId}/import/software [post]
func ImportSoftware(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	connID := c.Param("connId")
	if connID == "" {
		return common.ReturnErrorMsg(c, "Please provide the connId.")
	}

	showDefaultPackagesStr := c.QueryParam("show_default_packages")
	showDefaultPackages, _ := strconv.ParseBool(showDefaultPackagesStr)

	_, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	savedSoftwareInfo, err := doImportSoftware(connID, showDefaultPackages)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, savedSoftwareInfo, " ")
}

// ImportSoftwareSourceGroup godoc
//
//	@ID				import-software-source-group
//	@Summary		Import Software Source Group
//	@Description	Import software information for the connections in the source group through the agent. Connections without an agent (on-prem k8s, CSP resources other than VMs, CSP VMs without an IP address, minio connections other than ssh-tunnel) are skipped. A connection that fails is listed with status failed and does not stop the others; the request fails only when every connection fails.
//	@Tags			[Import] Import source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Param			show_default_packages query bool false "Enable for show all packages include default packages. (Default: false)"
//	@Success		200	{object}	[]model.SavedSoftwareInfo	"Successfully saved the software information"
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to save the software information"
//	@Router			/source_group/{sgId}/import/software [post]
func ImportSoftwareSourceGroup(c echo.Context) error {
	sgID := c.Param("sgId")
	if sgID == "" {
		return common.ReturnErrorMsg(c, "Please provide the sgId.")
	}

	showDefaultPackagesStr := c.QueryParam("show_default_packages")
	showDefaultPackages, _ := strconv.ParseBool(showDefaultPackagesStr)

	sourceGroup, err := dao.SourceGroupGet(sgID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	list, err := dao.ConnectionInfoGetList(&model.ConnectionInfo{SourceGroupID: sgID}, 0, 0)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	// Only connections with an agent behind them are collected; a CSP
	// resource without one would fail on SSH and stop the whole group.
	savedSoftwareInfoList, err := importEach(agentImportTargets(sourceGroup, *list),
		func(connID string) (*model.SavedSoftwareInfo, error) {
			return doImportSoftware(connID, showDefaultPackages)
		}, failedSavedSoftwareInfo)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, savedSoftwareInfoList, " ")
}

// ImportKubernetes godoc
//
//	@ID				import-kubernetes
//	@Summary		Import kubernetes
//	@Description	Import the kubernetes information.
//	@Tags			[Import] Import source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Param			connId path string true "ID of the connection info."
//	@Success		200	{object}	model.SavedKubernetesInfo	"Successfully saved the kubernetes information"
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to save the kubernetes information"
//	@Router			/source_group/{sgId}/connection_info/{connId}/import/kubernetes [post]
func ImportKubernetes(c echo.Context) error {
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

	savedKubernetesInfo, err := doImportKubernetes(connID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, savedKubernetesInfo, " ")
}

// ImportKubernetesSourceGroup godoc
//
//	@ID				import-kubernetes-source-group
//	@Summary		Import Kubernetes Source Group
//	@Description	Import kubernetes information for the connections in the source group through the agent. Connections without an agent (on-prem k8s, CSP resources other than VMs, CSP VMs without an IP address, minio connections other than ssh-tunnel) are skipped. A connection that fails is listed with status failed and does not stop the others; the request fails only when every connection fails.
//	@Tags			[Import] Import source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Success		200	{object}	[]model.SavedKubernetesInfo	"Successfully saved the kubernetes information"
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to save the kubernetes information"
//	@Router			/source_group/{sgId}/import/kubernetes [post]
func ImportKubernetesSourceGroup(c echo.Context) error {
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

	// Only connections with an agent behind them are collected; a CSP
	// resource without one would fail on SSH and stop the whole group.
	savedKubernetesInfoList, err := importEach(agentImportTargets(sourceGroup, *list),
		doImportKubernetes, failedSavedKubernetesInfo)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, savedKubernetesInfoList, " ")
}

// ImportHelm godoc
//
//	@ID				import-helm
//	@Summary		Import helm
//	@Description	Import the helm information.
//	@Tags			[Import] Import source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Param			connId path string true "ID of the connection info."
//	@Success		200	{object}	model.SavedHelmInfo	"Successfully saved the helm information"
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to save the helm information"
//	@Router			/source_group/{sgId}/connection_info/{connId}/import/helm [post]
func ImportHelm(c echo.Context) error {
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

	savedHelmInfo, err := doImportHelm(connID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, savedHelmInfo, " ")
}

// ImportHelmSourceGroup godoc
//
//	@ID				import-helm-source-group
//	@Summary		Import helm Source Group
//	@Description	Import helm information for the connections in the source group through the agent. Connections without an agent (on-prem k8s, CSP resources other than VMs, CSP VMs without an IP address, minio connections other than ssh-tunnel) are skipped. A connection that fails is listed with status failed and does not stop the others; the request fails only when every connection fails.
//	@Tags			[Import] Import source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Success		200	{object}	[]model.SavedHelmInfo	"Successfully saved the helm information"
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to save the helm information"
//	@Router			/source_group/{sgId}/import/helm [post]
func ImportHelmSourceGroup(c echo.Context) error {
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

	// Only connections with an agent behind them are collected; a CSP
	// resource without one would fail on SSH and stop the whole group.
	savedHelmInfoList, err := importEach(agentImportTargets(sourceGroup, *list),
		doImportHelm, failedSavedHelmInfo)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, savedHelmInfoList, " ")
}

// ImportData godoc
//
//	@ID				import-data
//	@Summary		Import data
//	@Description	Import the data information.
//	@Tags			[Import] Import source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Param			connId path string true "ID of the connection info."
//	@Success		200	{object}	model.SavedDataInfo	"Successfully saved the data information"
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to save the data information"
//	@Router			/source_group/{sgId}/connection_info/{connId}/import/data [post]
func ImportData(c echo.Context) error {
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

	savedDataInfo, err := doImportData(connID)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, savedDataInfo, " ")
}

// ImportDataSourceGroup godoc
//
//	@ID				import-data-source-group
//	@Summary		Import Data Source Group
//	@Description	Import data information for the connections in the source group through the agent. Connections without an agent (on-prem k8s, CSP resources other than VMs, CSP VMs without an IP address, minio connections other than ssh-tunnel) are skipped. A connection that fails is listed with status failed and does not stop the others; the request fails only when every connection fails.
//	@Tags			[Import] Import source info
//	@Accept			json
//	@Produce		json
//	@Param			sgId path string true "ID of the source group."
//	@Success		200	{object}	[]model.SavedDataInfo	"Successfully saved the data information"
//	@Failure		400	{object}	common.ErrorResponse	"Sent bad request."
//	@Failure		500	{object}	common.ErrorResponse	"Failed to save the data information"
//	@Router			/source_group/{sgId}/import/data [post]
func ImportDataSourceGroup(c echo.Context) error {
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

	// Only connections with an agent behind them are collected; a CSP
	// resource without one would fail on SSH and stop the whole group.
	savedDataInfoList, err := importEach(agentImportTargets(sourceGroup, *list),
		doImportData, failedSavedDataInfo)
	if err != nil {
		return common.ReturnErrorMsg(c, err.Error())
	}

	return c.JSONPretty(http.StatusOK, savedDataInfoList, " ")
}
