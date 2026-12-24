package server

import (
	"crypto/subtle"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/cloud-barista/cm-honeybee/server/common"
	"github.com/cloud-barista/cm-honeybee/server/lib/config"
	_ "github.com/cloud-barista/cm-honeybee/server/pkg/api/rest/docs" // Honeybee Documentation
	"github.com/cloud-barista/cm-honeybee/server/pkg/api/rest/middlewares"
	"github.com/cloud-barista/cm-honeybee/server/pkg/api/rest/route"
	"github.com/jollaman999/utils/logger"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

const (
	infoColor   = "\033[1;34m%s\033[0m"
	noticeColor = "\033[1;36m%s\033[0m"
)

const (
	website = " https://github.com/cloud-barista/cm-honeybee"
)

func getLocalIP() string {
	conn, err := net.Dial("udp", "8.8.8.8:80")
	if err != nil {
		logger.Println(logger.ERROR, true, err)
		return ""
	}
	defer func() {
		_ = conn.Close()
	}()
	localAddr := conn.LocalAddr().(*net.UDPAddr)
	localIP := strings.Split(localAddr.String(), ":")
	if len(localIP) == 0 {
		logger.Println(logger.ERROR, true, "Failed to get local IP.")
		return ""
	}

	return localIP[0]
}

// @title CM-Honeybee Server REST API
// @version latest
// @description Collecting and Aggregating server module

// @license.name Apache 2.0
// @license.url http://www.apache.org/licenses/LICENSE-2.0.html

// @BasePath /honeybee

func Init() {
	e := echo.New()

	e.Use(middlewares.CustomLogger())

	if authEnabled, _ := strconv.ParseBool(strings.TrimSpace(config.CMHoneybeeConfig.CMHoneybee.API.Auth.Enabled)); authEnabled {
		expectedUser := config.CMHoneybeeConfig.CMHoneybee.API.Auth.Username
		expectedPass := config.CMHoneybeeConfig.CMHoneybee.API.Auth.Password
		e.Use(middleware.BasicAuthWithConfig(middleware.BasicAuthConfig{
			Skipper: func(c echo.Context) bool {
				p := c.Request().URL.Path
				if p == "/honeybee/readyz" || strings.HasPrefix(p, "/honeybee/api") {
					return true
				}
				switch p {
				case "", "/", "/honeybee", "/honeybee/":
					return true
				}
				return false
			},
			Validator: func(username, password string, c echo.Context) (bool, error) {
				userOK := subtle.ConstantTimeCompare([]byte(username), []byte(expectedUser)) == 1
				passOK := subtle.ConstantTimeCompare([]byte(password), []byte(expectedPass)) == 1
				return userOK && passOK, nil
			},
		}))
	}

	// Hide Echo Banner
	e.HideBanner = true

	route.RegisterConnectionInfo(e)
	route.RegisterSourceGroup(e)
	route.RegisterCSP(e)
	route.RegisterImport(e)
	route.RegisterImportFS(e)
	route.RegisterImportObjectStorage(e)
	route.RegisterImportDB(e)
	route.RegisterGet(e)
	route.RegisterGetRefined(e)
	route.RegisterSwagger(e)
	route.RegisterUtility(e)
	route.RegisterBenchmark(e)

	// Display API Docs Dashboard when server starts
	endpoint := getLocalIP() + ":" + config.CMHoneybeeConfig.CMHoneybee.Listen.Port
	apiDocsDashboard := " http://" + endpoint + "/" + strings.ToLower(common.ShortModuleName) + "/api/index.html"

	fmt.Println("\n ")
	fmt.Println(" CM-Honeybee repository:")
	fmt.Printf(infoColor, website)
	fmt.Println("\n ")
	fmt.Println(" API Docs Dashboard:")
	fmt.Printf(noticeColor, apiDocsDashboard)
	fmt.Println("\n ")

	err := e.Start(":" + config.CMHoneybeeConfig.CMHoneybee.Listen.Port)
	logger.Panicln(logger.ERROR, true, err)
}
