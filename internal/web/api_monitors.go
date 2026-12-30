package web

import (
	"crypto/rand"
	"encoding/json/jsontext"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"uppies/internal/check"
	"uppies/internal/health"
	"uppies/internal/store"
)

type apiMonitor struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	Tags           []string      `json:"tags"`
	Kind           string        `json:"kind"`
	IntervalS      int           `json:"interval_s"`
	TimeoutMs      int           `json:"timeout_ms"`
	Retries        int           `json:"retries"`
	RetryIntervalS int           `json:"retry_interval_s"`
	RecoveryChecks int           `json:"recovery_checks"`
	Paused         bool          `json:"paused"`
	Status         health.Status `json:"status"`
	StatusSince    time.Time     `json:"status_since"`
	LastCheckAt    *time.Time    `json:"last_check_at"`
	LastLatencyMs  *int64        `json:"last_latency_ms"`
	LastPushAt     *time.Time    `json:"last_push_at"`
	CertExpiresAt  *time.Time    `json:"cert_expires_at"`

	AutoCreateIncident  string `json:"auto_create_incident"`
	AutoResolveIncident string `json:"auto_resolve_incident"`
	IgnoreTLSErrors     bool   `json:"ignore_tls_errors"`
	HTTPMethod          string `json:"http_method"`
	AcceptedStatusCodes string `json:"accepted_status_codes"`
	DANE                bool   `json:"dane"`

	GroupRule string   `json:"group_rule"`
	MemberIDs []string `json:"member_ids"`
}

func (m apiMonitor) cursor() string { return m.ID }

func apiOptionalTime(ms int64) *time.Time {
	if ms == 0 {
		return nil
	}
	at := time.UnixMilli(ms).UTC()
	return &at
}

func monitorJSON(m store.Monitor) apiMonitor {
	// Targets, keywords, request headers, proxy URLs, raw errors and push credentials stay out of API responses.
	var latency *int64
	if m.LastCheckAtMs != 0 {
		latency = &m.LastLatencyMs
	}
	memberIDs := make([]string, len(m.MemberIDs))
	for i, id := range m.MemberIDs {
		memberIDs[i] = strconv.FormatInt(id, 10)
	}
	return apiMonitor{
		ID: strconv.FormatInt(m.ID, 10), Name: m.Name, Tags: monitorTags(m.Tags), Kind: m.Kind,
		IntervalS: m.IntervalS, TimeoutMs: m.TimeoutMs, Retries: m.Retries,
		RetryIntervalS: m.RetryIntervalS, RecoveryChecks: m.RecoveryChecks, Paused: m.Paused,
		AutoCreateIncident: m.AutoCreateIncident, AutoResolveIncident: m.AutoResolveIncident,
		IgnoreTLSErrors: m.IgnoreTLSErrors, HTTPMethod: m.HTTPMethod, AcceptedStatusCodes: m.AcceptedStatusCodes, DANE: m.DANE,
		GroupRule: m.GroupRule, MemberIDs: memberIDs,
		Status: m.Tracker.Status, StatusSince: time.UnixMilli(m.StatusSinceMs).UTC(),
		LastCheckAt: apiOptionalTime(m.LastCheckAtMs), LastLatencyMs: latency,
		LastPushAt: apiOptionalTime(m.LastPushAtMs), CertExpiresAt: apiOptionalTime(m.CertExpiresAtMs),
	}
}

type monitorPatch struct {
	Name           *string   `json:"name"`
	Tags           *[]string `json:"tags"`
	Kind           *string   `json:"kind"`
	Target         *string   `json:"target"`
	Keyword        *string   `json:"keyword"`
	IntervalS      *int      `json:"interval_s"`
	TimeoutMs      *int      `json:"timeout_ms"`
	Retries        *int      `json:"retries"`
	RetryIntervalS *int      `json:"retry_interval_s"`
	RecoveryChecks *int      `json:"recovery_checks"`
	Paused         *bool     `json:"paused"`

	AutoCreateIncident  *string        `json:"auto_create_incident"`
	AutoResolveIncident *string        `json:"auto_resolve_incident"`
	IgnoreTLSErrors     *bool          `json:"ignore_tls_errors"`
	HTTPMethod          *string        `json:"http_method"`
	AcceptedStatusCodes *string        `json:"accepted_status_codes"`
	HTTPHeaders         jsontext.Value `json:"http_headers"`
	SOCKSProxy          *string        `json:"socks_proxy"`
	DANE                *bool          `json:"dane"`
	GroupRule           *string        `json:"group_rule"`
	MemberIDs           *[]string      `json:"member_ids"`
}

func (input monitorPatch) apply(m *store.Monitor) error {
	creating := m.ID == 0
	if input.Name != nil {
		m.Name = strings.TrimSpace(*input.Name)
	}
	if creating || input.Name != nil {
		if err := apiText("name", m.Name, 1, 120); err != nil {
			return err
		}
	}

	if input.Tags != nil {
		tags := strings.Join(monitorTags(strings.Join(*input.Tags, ",")), ", ")
		if err := apiText("tags", tags, 0, 1000); err != nil {
			return err
		}
		m.Tags = tags
	}

	oldKind, oldTarget := m.Kind, m.Target
	if input.Kind != nil {
		if !slices.Contains(check.Kinds, *input.Kind) {
			return invalidAPIField("kind", "Use a supported monitor kind.")
		}
		m.Kind = *input.Kind
	}
	if input.Target != nil {
		m.Target = strings.TrimSpace(*input.Target)
	}
	if m.Kind == check.KindPush || m.Kind == check.KindGroup {
		if input.Target != nil && m.Target != "" {
			return invalidAPIField("target", "Push and group monitors have no target.")
		}
		// The schema wants a target, so these kinds store their kind.
		m.Target = m.Kind
	} else {
		if oldKind != m.Kind && input.Target == nil {
			return invalidAPIField("target", "Supply a target when changing to this monitor kind.")
		}
		if creating || input.Target != nil {
			if err := apiText("target", m.Target, 1, 2048); err != nil {
				return err
			}
			if check.ValidateTarget(m.Kind, m.Target) != nil {
				return invalidAPIField("target", "Use a valid target for this monitor kind.")
			}
			if m.Kind == check.KindTCP {
				host, port, _ := net.SplitHostPort(m.Target) // ValidateTarget checked the split.
				number, err := strconv.Atoi(port)
				if err != nil || number < 1 || number > 65_535 || strings.ContainsAny(host, "/\\ \t\r\n") {
					return invalidAPIField("target", "Use a host and a numeric port from 1 to 65535.")
				}
			}
		}
	}
	if m.Kind != check.KindPush {
		m.PushToken = ""
		m.PushTokenHash = ""
	} else if m.PushToken == "" && m.PushTokenHash == "" {
		m.PushToken = rand.Text()
	}
	if input.GroupRule != nil {
		if !slices.Contains(store.GroupRules, *input.GroupRule) {
			return invalidAPIField("group_rule", "Use any or all.")
		}
		if m.Kind != check.KindGroup && *input.GroupRule != store.GroupAnyDown {
			return invalidAPIField("group_rule", "Only group monitors have a group rule.")
		}
		m.GroupRule = *input.GroupRule
	}
	if input.MemberIDs != nil {
		ids, err := apiIDs("member_ids", *input.MemberIDs)
		if err != nil {
			return err
		}
		if m.Kind != check.KindGroup && len(ids) > 0 {
			return invalidAPIField("member_ids", "Only group monitors have members.")
		}
		m.MemberIDs = ids
	}
	if m.Kind != check.KindGroup {
		// Changing a group to another kind clears its members and rule.
		m.GroupRule, m.MemberIDs = store.GroupAnyDown, nil
	}
	if input.Keyword != nil {
		if m.Kind != check.KindHTTP && *input.Keyword != "" {
			return invalidAPIField("keyword", "Only HTTP monitors accept a keyword.")
		}
		if err := apiText("keyword", *input.Keyword, 0, 200); err != nil {
			return err
		}
		m.Keyword = *input.Keyword
	}
	if input.IgnoreTLSErrors != nil {
		if !check.CanIgnoreTLSErrors(m.Kind) && *input.IgnoreTLSErrors {
			return invalidAPIField("ignore_tls_errors", "Only HTTP, QUIC and SMTP monitors can ignore TLS errors.")
		}
		m.IgnoreTLSErrors = *input.IgnoreTLSErrors
	}
	if input.DANE != nil {
		if m.Kind != check.KindHTTP && *input.DANE {
			return invalidAPIField("dane", "Only HTTP monitors can validate with DANE.")
		}
		m.DANE = *input.DANE
	}
	if input.HTTPMethod != nil {
		if !slices.Contains(check.HTTPMethods, *input.HTTPMethod) {
			return invalidAPIField("http_method", "Use GET or HEAD.")
		}
		if m.Kind != check.KindHTTP && *input.HTTPMethod != http.MethodGet {
			return invalidAPIField("http_method", "Only HTTP monitors can send HEAD.")
		}
		m.HTTPMethod = *input.HTTPMethod
	}
	if input.AcceptedStatusCodes != nil {
		value := strings.TrimSpace(*input.AcceptedStatusCodes)
		if m.Kind != check.KindHTTP && value != "" {
			return invalidAPIField("accepted_status_codes", "Only HTTP monitors accept custom status codes.")
		}
		if err := check.ValidateHTTPStatusCodes(value); err != nil {
			return invalidAPIField("accepted_status_codes", err.Error()+".")
		}
		m.AcceptedStatusCodes = value
	}
	if input.SOCKSProxy != nil {
		value := strings.TrimSpace(*input.SOCKSProxy)
		if m.Kind != check.KindHTTP && value != "" {
			return invalidAPIField("socks_proxy", "Only HTTP monitors accept a SOCKS proxy.")
		}
		if _, err := check.ParseSOCKSProxy(value); err != nil {
			return invalidAPIField("socks_proxy", err.Error()+".")
		}
		if !creating && input.Target == nil {
			return invalidAPIField("target", "Supply the target when setting the SOCKS proxy.")
		}
		m.SOCKSProxy = value
	} else if m.Target != oldTarget {
		m.SOCKSProxy = ""
	}
	if input.HTTPHeaders != nil {
		value := strings.TrimSpace(string(input.HTTPHeaders))
		headers, err := check.ParseHTTPHeaders(value)
		if err != nil {
			return invalidAPIField("http_headers", err.Error()+".")
		}
		if len(headers) == 0 {
			value = ""
		} else if m.Kind != check.KindHTTP {
			return invalidAPIField("http_headers", "Only HTTP monitors accept request headers.")
		}
		m.HTTPHeaders = value
	} else if m.Target != oldTarget || input.SOCKSProxy != nil {
		// A change of routing must not forward headers saved for the old route.
		m.HTTPHeaders = ""
	}
	if oldKind != m.Kind && !check.CanIgnoreTLSErrors(m.Kind) {
		m.IgnoreTLSErrors = false
	}
	if oldKind != m.Kind && m.Kind != check.KindHTTP {
		m.Keyword = ""
		m.HTTPMethod = http.MethodGet
		m.AcceptedStatusCodes = ""
		m.HTTPHeaders = ""
		m.SOCKSProxy = ""
		m.DANE = false
	}
	if m.DANE {
		if err := check.ValidateDANE(m.Target, m.IgnoreTLSErrors); err != nil {
			return invalidAPIField("dane", err.Error()+".")
		}
	}
	if m.HTTPMethod == http.MethodHead && m.Keyword != "" {
		return invalidAPIField("keyword", "A HEAD answer has no body to search. Use GET or clear the keyword.")
	}

	for _, field := range []struct {
		key          string
		value, dest  *int
		minimum, max int
	}{
		{"interval_s", input.IntervalS, &m.IntervalS, 20, 86_400},
		{"timeout_ms", input.TimeoutMs, &m.TimeoutMs, 1000, 60_000},
		{"retries", input.Retries, &m.Retries, 0, 10},
		{"retry_interval_s", input.RetryIntervalS, &m.RetryIntervalS, 1, 3600},
		{"recovery_checks", input.RecoveryChecks, &m.RecoveryChecks, 1, 10},
	} {
		if field.value == nil {
			continue
		}
		value := *field.value
		if value < field.minimum || value > field.max {
			return invalidAPIField(field.key, fmt.Sprintf("Use an integer from %d to %d.", field.minimum, field.max))
		}
		*field.dest = value
	}
	if input.TimeoutMs != nil && m.TimeoutMs%1000 != 0 {
		return invalidAPIField("timeout_ms", "Use a whole number of seconds expressed in milliseconds.")
	}
	if input.AutoCreateIncident != nil {
		if !slices.Contains(store.IncidentCreateModes, *input.AutoCreateIncident) {
			return invalidAPIField("auto_create_incident", "Use off, draft or publish.")
		}
		m.AutoCreateIncident = *input.AutoCreateIncident
	}
	if input.AutoResolveIncident != nil {
		if !slices.Contains(store.IncidentResolveModes, *input.AutoResolveIncident) {
			return invalidAPIField("auto_resolve_incident", "Use off, drafts or all.")
		}
		m.AutoResolveIncident = *input.AutoResolveIncident
	}
	if input.Paused != nil {
		m.Paused = *input.Paused
	}
	return nil
}

func (s *Server) authorizeMonitorIncidentPolicy(w http.ResponseWriter, r *http.Request, input monitorPatch) bool {
	if input.AutoCreateIncident != nil && *input.AutoCreateIncident == store.IncidentCreatePublish {
		if !s.checkAPIPermission(w, r, incidentsCreate) || !s.checkAPIPermission(w, r, incidentsPublish) {
			return false
		}
	}
	if input.AutoResolveIncident != nil && *input.AutoResolveIncident == store.IncidentResolveAll {
		return s.checkAPIPermission(w, r, incidentsUpdate)
	}
	return true
}

func (s *Server) apiListMonitors(w http.ResponseWriter, r *http.Request) {
	apiList(s, w, r, s.store.MonitorsAfter, monitorJSON)
}

func (s *Server) apiReadMonitor(w http.ResponseWriter, r *http.Request) {
	id, err := apiPathID(r, "id")
	if err != nil {
		s.apiFailure(w, r, err)
		return
	}
	m, err := s.store.Monitor(r.Context(), id)
	if err != nil {
		s.apiFailure(w, r, err)
		return
	}
	s.apiJSON(w, r, http.StatusOK, monitorJSON(m))
}

func (s *Server) apiCreateMonitor(w http.ResponseWriter, r *http.Request) {
	var input monitorPatch
	if !s.decodeAPIJSON(w, r, &input) {
		return
	}
	m := defaultMonitor()
	if err := input.apply(&m); err != nil {
		s.apiFailure(w, r, err)
		return
	}
	if !s.authorizeMonitorIncidentPolicy(w, r, input) {
		return
	}
	id, err := s.store.CreateMonitor(r.Context(), m, s.now().UnixMilli())
	if err != nil {
		s.apiFailure(w, r, err)
		return
	}
	s.monitorsChanged()
	s.apiCreated(w, r, "/api/v1/monitors", id)
}

func (s *Server) apiUpdateMonitor(w http.ResponseWriter, r *http.Request) {
	id, err := apiPathID(r, "id")
	if err != nil {
		s.apiFailure(w, r, err)
		return
	}
	var input monitorPatch
	if !s.decodeAPIJSON(w, r, &input) {
		return
	}
	if !s.authorizeMonitorIncidentPolicy(w, r, input) {
		return
	}
	if err := s.store.EditMonitor(r.Context(), id, input.apply); err != nil {
		s.apiFailure(w, r, err)
		return
	}
	s.monitorsChanged()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) apiDeleteMonitor(w http.ResponseWriter, r *http.Request) {
	id, err := apiPathID(r, "id")
	if err == nil {
		err = s.store.DeleteMonitor(r.Context(), id)
	}
	if err != nil {
		s.apiFailure(w, r, err)
		return
	}
	s.monitorsChanged()
	w.WriteHeader(http.StatusNoContent)
}

type apiMonitorChannels struct {
	ChannelIDs []string `json:"alert_channel_ids"`
}

func (s *Server) apiReadMonitorChannels(w http.ResponseWriter, r *http.Request) {
	id, err := apiPathID(r, "id")
	if err != nil {
		s.apiFailure(w, r, err)
		return
	}
	channels, err := s.store.MonitorChannelIDs(r.Context(), id)
	if err != nil {
		s.apiFailure(w, r, err)
		return
	}
	result := apiMonitorChannels{ChannelIDs: make([]string, len(channels))}
	for i, channelID := range channels {
		result.ChannelIDs[i] = strconv.FormatInt(channelID, 10)
	}
	s.apiJSON(w, r, http.StatusOK, result)
}

func (s *Server) apiWriteMonitorChannels(w http.ResponseWriter, r *http.Request) {
	id, err := apiPathID(r, "id")
	if err != nil {
		s.apiFailure(w, r, err)
		return
	}
	var input apiMonitorChannels
	if !s.decodeAPIJSON(w, r, &input) {
		return
	}
	if input.ChannelIDs == nil {
		s.apiFailure(w, r, invalidAPIField("alert_channel_ids", "Supply an array of IDs. Use an empty array to clear assignments."))
		return
	}
	channels, err := apiIDs("alert_channel_ids", input.ChannelIDs)
	if err == nil {
		err = s.store.ReplaceMonitorChannels(r.Context(), id, channels)
	}
	if err != nil {
		s.apiFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
