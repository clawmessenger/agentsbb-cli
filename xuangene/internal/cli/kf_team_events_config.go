package cli

// KfTeamEventsConfig is the profile config block for the local team events
// endpoint (contract §2.4): `{"team_events":{"enabled":true}}`.
type KfTeamEventsConfig struct {
	Enabled bool `json:"enabled"`
}
