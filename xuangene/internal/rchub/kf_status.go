package rchub

// RcHubStatus is the additive rc_hub object on daemon /health and
// `daemon status --output json`. All fields are always present (no omitempty);
// zero-value semantics are frozen by the v1 contract.
type RcHubStatus struct {
	Enabled         bool   `json:"enabled"`
	Attached        bool   `json:"attached"`
	PID             int    `json:"pid"`
	HubVersion      string `json:"hubVersion"`
	ProtocolVersion int    `json:"protocolVersion"`
	ConnectionState string `json:"connectionState"`
	DegradeReason   string `json:"degradeReason"`
}

// DisabledRcHubStatus is the status when XUANGENE_RC_HUB is off (POC default).
func DisabledRcHubStatus() RcHubStatus {
	return RcHubStatus{Enabled: false, DegradeReason: DegradeDisabled}
}

// DegradedRcHubStatus is the status after an attach/ensure/handshake failure;
// stale pid/version/state are deliberately reset.
func DegradedRcHubStatus(reason string) RcHubStatus {
	return RcHubStatus{Enabled: true, DegradeReason: reason}
}
