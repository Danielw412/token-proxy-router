package tailscale

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/setup"
	"golang.org/x/sync/singleflight"
)

const (
	dnsCacheTTL    = 5 * time.Minute
	reportCacheTTL = 15 * time.Second
)

type reportProbeKey struct {
	client     *Client
	serverPort int
	preferred  int
}

type reportProbeResult struct {
	status      Status
	port        int
	exposed     bool
	exposureErr error
	expires     time.Time
}

var (
	defaultClient = NewClient()

	dnsMu      sync.Mutex
	dnsClient  *Client
	dnsName    string
	dnsExpires time.Time
	dnsGroup   singleflight.Group

	reportMu    sync.Mutex
	reportKey   reportProbeKey
	reportCache reportProbeResult
	reportGroup singleflight.Group

	defaultChecker = &Checker{
		Settings: func() Identity { return LoadState().Identity },
		Whois:    func(ctx context.Context, addr string) (string, error) { return defaultClient.Whois(ctx, addr) },
		DNSName:  cachedDNSName,
	}
)

func cachedDNSName(ctx context.Context) string {
	client := defaultClient
	now := time.Now()
	dnsMu.Lock()
	if dnsClient == client && dnsName != "" && now.Before(dnsExpires) {
		name := dnsName
		dnsMu.Unlock()
		return name
	}
	dnsMu.Unlock()

	value, _, _ := dnsGroup.Do("dns", func() (any, error) {
		status := client.Status(context.WithoutCancel(ctx))
		dnsMu.Lock()
		dnsClient = client
		dnsName = status.DNSName
		dnsExpires = time.Now().Add(dnsCacheTTL)
		dnsMu.Unlock()
		return status.DNSName, nil
	})
	name, _ := value.(string)
	return name
}

func invalidateReportCache() {
	reportMu.Lock()
	reportCache = reportProbeResult{}
	reportKey = reportProbeKey{}
	reportMu.Unlock()
}

// CheckIdentity reports whether a management request may skip the key. It is the
// hook called from upstream's management Middleware.
func CheckIdentity(r *http.Request, bindHost string) bool {
	_, ok := defaultChecker.Check(r, bindHost)
	return ok
}

// ServeSession answers GET /v8/management/tpr-public/session. It needs no key and
// reveals a login only when identity sign-in actually applies to this request, so
// a spoofed header gets back nothing it did not already send.
func ServeSession(c *gin.Context, bindHost string) {
	login, ok := defaultChecker.Check(c.Request, bindHost)
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"identity_login": ok, "login": login})
}

// Report is the GET /tailscale response.
type Report struct {
	Installed bool           `json:"installed"`
	LoggedIn  bool           `json:"logged_in"`
	DNSName   string         `json:"dns_name"`
	Exposed   bool           `json:"exposed"`
	URL       string         `json:"url"`
	Port      int            `json:"port"`
	CanExpose bool           `json:"can_expose"`
	Hint      string         `json:"hint"`
	Identity  IdentityReport `json:"identity"`
}

// IdentityReport is the identity part of Report.
type IdentityReport struct {
	Enabled       bool     `json:"enabled"`
	AllowedLogins []string `json:"allowed_logins"`
	Available     bool     `json:"available"`
	// Reason says why identity sign-in is unavailable on this OS.
	Reason string `json:"reason,omitempty"`
}

// probeCLI queries tailscale status and serve status concurrently so a cold
// report pays one CLI round-trip instead of two back-to-back.
func (c *Client) probeCLI(ctx context.Context, serverPort, preferred int) reportProbeResult {
	if c.Binary() == "" {
		return reportProbeResult{status: c.Status(ctx)}
	}
	var (
		wg          sync.WaitGroup
		status      Status
		port        int
		exposed     bool
		exposureErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		status = c.Status(ctx)
	}()
	go func() {
		defer wg.Done()
		port, exposed, exposureErr = c.FindExposure(ctx, serverPort, preferred)
	}()
	wg.Wait()
	return reportProbeResult{
		status:      status,
		port:        port,
		exposed:     exposed,
		exposureErr: exposureErr,
	}
}

func (c *Client) assembleReport(probe reportProbeResult, info setup.ServerInfo, state State) Report {
	status := probe.status
	report := Report{
		Installed: status.Installed,
		LoggedIn:  status.LoggedIn,
		DNSName:   status.DNSName,
		Port:      state.Port,
		Hint:      status.Hint,
		CanExpose: status.LoggedIn && status.DNSName != "",
	}
	if report.Port == 0 {
		report.Port = DefaultPort
	}
	report.Identity = IdentityReport{
		Enabled:       state.Identity.Enabled,
		AllowedLogins: append([]string{}, state.Identity.AllowedLogins...),
		Available:     identitySupported && status.LoggedIn && status.DNSName != "" && setup.IsLoopbackHost(info.Host),
	}
	if !identitySupported {
		report.Identity.Reason = identityUnsupportedReason
	}
	if !status.LoggedIn {
		return report
	}
	switch {
	case probe.exposureErr != nil:
		report.Hint = "Could not read the current serve settings: " + probe.exposureErr.Error()
	case probe.exposed:
		report.Exposed = true
		report.Port = probe.port
		report.URL = c.URLFor(status.DNSName, probe.port)
	}
	return report
}

// BuildReport gathers the state shown by `tpr status` and the panel.
func (c *Client) BuildReport(ctx context.Context, info setup.ServerInfo, state State) Report {
	return c.assembleReport(c.probeCLI(ctx, info.Port, state.Port), info, state)
}

func buildReportCached(ctx context.Context, info setup.ServerInfo, state State) Report {
	client := defaultClient
	key := reportProbeKey{client: client, serverPort: info.Port, preferred: state.Port}
	now := time.Now()
	reportMu.Lock()
	if reportKey == key && now.Before(reportCache.expires) {
		probe := reportCache
		reportMu.Unlock()
		return client.assembleReport(probe, info, state)
	}
	reportMu.Unlock()

	value, _, _ := reportGroup.Do(fmt.Sprintf("%p:%d:%d", client, info.Port, state.Port), func() (any, error) {
		probe := client.probeCLI(context.WithoutCancel(ctx), info.Port, state.Port)
		probe.expires = time.Now().Add(reportCacheTTL)
		reportMu.Lock()
		reportKey = key
		reportCache = probe
		reportMu.Unlock()
		if probe.status.DNSName != "" {
			dnsMu.Lock()
			dnsClient = client
			dnsName = probe.status.DNSName
			dnsExpires = time.Now().Add(dnsCacheTTL)
			dnsMu.Unlock()
		}
		return probe, nil
	})
	probe, _ := value.(reportProbeResult)
	return client.assembleReport(probe, info, state)
}

// URLFor returns the tailnet URL for a published port.
func (c *Client) URLFor(dnsName string, port int) string {
	if dnsName == "" {
		return ""
	}
	if port == 443 {
		return "https://" + dnsName
	}
	return fmt.Sprintf("https://%s:%d", dnsName, port)
}

// HubURL returns the tailnet URL of this server, or "" when it is not published.
func HubURL(ctx context.Context, info setup.ServerInfo) string {
	return buildReportCached(ctx, info, LoadState()).URL
}

func currentInfo() (setup.ServerInfo, error) {
	return setup.LoadServerInfo(setup.ActiveConfigPath())
}

func init() {
	tpr.AddRoutes(func(group *gin.RouterGroup) {
		group.GET("/tailscale", handleGet)
		group.POST("/tailscale/expose", handleExpose)
		group.DELETE("/tailscale/expose", handleUnexpose)
		group.PUT("/tailscale/identity", handleIdentity)
	})
}

func handleGet(c *gin.Context) {
	info, err := currentInfo()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read the config: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, buildReportCached(c.Request.Context(), info, LoadState()))
}

// Publish exposes the server and remembers the port.
func (c *Client) Publish(ctx context.Context, port int, info setup.ServerInfo) (string, error) {
	if port == 0 {
		port = DefaultPort
	}
	if err := c.Expose(ctx, port, info.Port); err != nil {
		return "", err
	}
	state := LoadState()
	state.Port = port
	if err := SaveState(state); err != nil {
		return "", fmt.Errorf("save tailnet state: %w", err)
	}
	return c.URLFor(c.Status(ctx).DNSName, port), nil
}

// Unpublish removes the published mapping for this server, if there is one.
func (c *Client) Unpublish(ctx context.Context, info setup.ServerInfo) error {
	state := LoadState()
	port, exposed, err := c.FindExposure(ctx, info.Port, state.Port)
	if err != nil {
		return err
	}
	if !exposed {
		return nil
	}
	return c.Unexpose(ctx, port, info.Port)
}

func handleExpose(c *gin.Context) {
	var body struct {
		Port int `json:"port"`
	}
	if err := c.ShouldBindJSON(&body); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "body must be JSON like {\"port\":8443}"})
		return
	}
	info, err := currentInfo()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read the config: " + err.Error()})
		return
	}
	if _, err := defaultClient.Publish(c.Request.Context(), body.Port, info); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	invalidateReportCache()
	c.JSON(http.StatusOK, buildReportCached(c.Request.Context(), info, LoadState()))
}

func handleUnexpose(c *gin.Context) {
	info, err := currentInfo()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read the config: " + err.Error()})
		return
	}
	if err := defaultClient.Unpublish(c.Request.Context(), info); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	invalidateReportCache()
	c.JSON(http.StatusOK, buildReportCached(c.Request.Context(), info, LoadState()))
}

func handleIdentity(c *gin.Context) {
	var body struct {
		Enabled       bool     `json:"enabled"`
		AllowedLogins []string `json:"allowed_logins"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "body must be JSON like {\"enabled\":true,\"allowed_logins\":[\"alice@example.com\"]}"})
		return
	}
	logins, err := NormalizeLogins(body.AllowedLogins)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	info, err := currentInfo()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read the config: " + err.Error()})
		return
	}
	if body.Enabled {
		if !identitySupported {
			c.JSON(http.StatusBadRequest, gin.H{"error": identityUnsupportedReason})
			return
		}
		if len(logins) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "add at least one allowed login before turning identity sign-in on"})
			return
		}
		if !setup.IsLoopbackHost(info.Host) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "identity sign-in needs the server bound to loopback; set server.host to 127.0.0.1 and restart"})
			return
		}
	}
	state := LoadState()
	state.Identity = Identity{Enabled: body.Enabled, AllowedLogins: logins}
	if err := SaveState(state); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not save: " + strings.TrimSpace(err.Error())})
		return
	}
	c.JSON(http.StatusOK, buildReportCached(c.Request.Context(), info, state))
}
