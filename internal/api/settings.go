package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"gopkg.in/yaml.v3"

	"github.com/ranklancer/bulwark/internal/config"
	"github.com/ranklancer/bulwark/internal/configstore"
	"github.com/ranklancer/bulwark/internal/store"
)

// settingsResponse is the wire shape of GET /api/v1/config/settings and
// the post-patch echo. Sections lists every section the API accepts on
// PATCH (including the restart-required metadata) so the dashboard
// renders the right tab set without re-keying the enumeration.
type settingsResponse struct {
	Settings configstore.SettingsOverride  `json:"settings"`
	Sections []configstore.SettingsSection `json:"sections"`
}

// effectiveConfigResponse is the wire shape of GET /api/v1/config/effective.
// It returns the post-merge yaml-style tree (secrets redacted) and a
// compact summary of which sections currently carry an override (so
// the dashboard can render "modified from yaml" badges).
type effectiveConfigResponse struct {
	Config             any      `json:"config"`
	OverriddenSections []string `json:"overridden_sections"`
}

func (h *StateHandler) getSettings(w http.ResponseWriter, _ *http.Request) {
	if h.ConfigStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, errEnvelope(errors.New("config store not configured")))
		return
	}
	writeJSON(w, http.StatusOK, settingsResponse{
		Settings: redactSettings(h.ConfigStore.Settings()),
		Sections: configstore.SettingsSections,
	})
}

// redactSettings returns a copy of o with secret fields replaced by
// the redactedMarker so the dashboard never sees the raw value. The
// PATCH path treats any field whose incoming value equals redactedMarker
// as "leave the persisted value untouched" — that lets the edit form
// pre-fill non-secret fields without forcing the operator to re-enter
// the token on every save.
func redactSettings(o configstore.SettingsOverride) configstore.SettingsOverride {
	if o.Snapshots != nil && o.Snapshots.Proxmox != nil && o.Snapshots.Proxmox.Token != nil && *o.Snapshots.Proxmox.Token != "" {
		// Deep-copy the affected branch so we don't mutate the
		// configstore's internal state.
		proxmoxCopy := *o.Snapshots.Proxmox
		redacted := redactedMarker
		proxmoxCopy.Token = &redacted
		snapsCopy := *o.Snapshots
		snapsCopy.Proxmox = &proxmoxCopy
		o.Snapshots = &snapsCopy
	}
	return o
}

const redactedMarker = "***"

// stripRedactedProxmoxToken removes the proxmox.token field from a
// snapshots-section PATCH payload when its value is the redactedMarker.
// This is the "leave token alone on edit" convention paired with
// redactSettings(). Returns the original bytes when there's nothing to
// strip; returns an error only on malformed JSON.
func stripRedactedProxmoxToken(raw []byte) ([]byte, error) {
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		// Let the regular decode path produce the friendlier error
		// message; here just pass through.
		return raw, nil
	}
	proxmoxAny, ok := generic["proxmox"].(map[string]any)
	if !ok {
		return raw, nil
	}
	tok, ok := proxmoxAny["token"].(string)
	if !ok || tok != redactedMarker {
		return raw, nil
	}
	delete(proxmoxAny, "token")
	out, err := json.Marshal(generic)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (h *StateHandler) getEffectiveConfig(w http.ResponseWriter, _ *http.Request) {
	if h.LoadedConfig == nil || h.ConfigStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, errEnvelope(errors.New("config not exposed")))
		return
	}
	settings := h.ConfigStore.Settings()
	merged := h.LoadedConfig.WithUISettings(settings.ToUISettings())

	// Round-trip through yaml + redact secrets so the dashboard renders
	// snake_case keys (matching the operator's yaml) and never sees a
	// literal token even when it has been overridden by env-var
	// substitution.
	raw, err := yaml.Marshal(merged)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errEnvelope(err))
		return
	}
	var tree any
	if err := yaml.Unmarshal(raw, &tree); err != nil {
		writeJSON(w, http.StatusInternalServerError, errEnvelope(err))
		return
	}
	redactSecrets(tree)

	writeJSON(w, http.StatusOK, effectiveConfigResponse{
		Config:             tree,
		OverriddenSections: overriddenSections(settings),
	})
}

func (h *StateHandler) patchSettingsSection(w http.ResponseWriter, r *http.Request) {
	if h.ConfigStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, errEnvelope(errors.New("config store not configured")))
		return
	}
	section := r.PathValue("section")
	if section == "" {
		writeJSON(w, http.StatusBadRequest, errEnvelope(errors.New("section path parameter is required")))
		return
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errEnvelope(fmt.Errorf("read body: %w", err)))
		return
	}
	if section == "snapshots" {
		// Honour the "leave token unchanged" convention: when the
		// dashboard echoes back the redacted placeholder we drop the
		// token from the incoming patch so the persisted secret
		// survives. Operators who want to clear the token send an
		// explicit empty string.
		var err error
		raw, err = stripRedactedProxmoxToken(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errEnvelope(err))
			return
		}
	}
	// Strict: unknown fields are rejected, and the merged effective config
	// must pass the same validators as config.Load before it is persisted.
	base := h.LoadedConfig
	if base == nil {
		base = config.Defaults()
	}
	out, err := h.ConfigStore.PatchSectionValidated(section, raw, decodeStrictJSON,
		func(o configstore.SettingsOverride) error {
			if base.Schedule.ScanInterval != "" && o.Schedule != nil && o.Schedule.CheckCron != nil && *o.Schedule.CheckCron != "" {
				return errors.New("schedule.check cannot be set from the dashboard: the schedule comes from scan_interval in the config file; remove scan_interval there to use a cron expression from the dashboard")
			}
			return base.WithUISettings(o.ToUISettings()).Validate()
		})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errEnvelope(err))
		return
	}
	if h.ReloadConfig != nil {
		h.ReloadConfig()
	}
	if h.Store != nil {
		h.Store.Audit(store.AuditEvent{
			Action: store.ActionConfigUpdated,
			Detail: fmt.Sprintf("section=%s", section),
		})
	}
	if h.Events != nil {
		h.Events.Publish(Event{
			Type:   EventConfigUpdated,
			Detail: "section=" + section,
		})
	}
	writeJSON(w, http.StatusOK, settingsResponse{
		Settings: out,
		Sections: configstore.SettingsSections,
	})
}

// overriddenSections returns the names of sections that currently carry
// at least one non-nil override field. The dashboard uses this to badge
// "modified from yaml" on tab headers.
func overriddenSections(s configstore.SettingsOverride) []string {
	out := make([]string, 0, 2)
	if s.Schedule != nil && (s.Schedule.CheckCron != nil) {
		out = append(out, "schedule")
	}
	if s.Classification != nil {
		c := s.Classification
		if c.DefaultRisk != nil || c.ChangelogMaxChars != nil ||
			(c.Policies != nil && hasAnyPolicy(c.Policies)) {
			out = append(out, "classification")
		}
	}
	return out
}

func hasAnyPolicy(p *configstore.PolicyOverride) bool {
	return p.Patch != nil || p.Minor != nil || p.Major != nil ||
		p.Digest != nil || p.Latest != nil ||
		p.LSIORebuild != nil || p.Prerelease != nil
}

// decodeStrictJSON is json.Unmarshal that rejects unknown fields and trailing
// data, so a typo in a dashboard PATCH is a 400 instead of a silent no-op.
func decodeStrictJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("unexpected data after JSON body")
	}
	return nil
}
