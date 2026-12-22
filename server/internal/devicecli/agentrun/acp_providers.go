package agentrun

// AcpTurnSpec describes how to launch an ACP server turn for an agent.
// Mirrors AGENT_ACP_PROVIDERS[...].turn in agent-acp-providers.ts.
type AcpTurnSpec struct {
	Args             []string
	Env              map[string]string
	ProviderFallback string
	Resume           string
	Authenticate     string
	SetConfig        []AcpConfigOption
	Label            string
}

type AcpConfigOption struct {
	ID    string
	Value string
}

var reasonixACPArgs = []string{
	"acp", "--profile", "balanced", "--planner", "auto",
	"--sandbox-network", "auto", "--sandbox-bash", "auto", "--workspace-only",
}

var acpTurnProviders = map[string]AcpTurnSpec{
	"kiro-cli": {
		Args: []string{"acp"}, ProviderFallback: "kiro", Resume: "load", Label: "Kiro CLI",
	},
	"qodercli": {
		Args: []string{"--yolo", "--acp"}, ProviderFallback: "qoder", Resume: "resume", Label: "Qoder CLI",
	},
	"qoderclicn": {
		Args: []string{"--yolo", "--acp"}, ProviderFallback: "qoder", Resume: "resume", Label: "Qoder CN CLI",
	},
	"traecli": {
		Args: []string{"acp", "serve", "--yolo"}, ProviderFallback: "trae", Resume: "load", Label: "TRAE CLI",
	},
	"dim": {
		Args: []string{"acp"}, ProviderFallback: "dim", Resume: "load", Label: "Dim Code",
		SetConfig: []AcpConfigOption{{ID: "permission", Value: "full-access"}, {ID: "mode", Value: "agent"}},
	},
	"reasonix": {
		Args: append([]string(nil), reasonixACPArgs...), ProviderFallback: "reasonix", Resume: "resume", Label: "Reasonix",
	},
}

func AcpTurnSpecFor(agentName string) (AcpTurnSpec, bool) {
	spec, ok := acpTurnProviders[agentName]
	if !ok {
		return AcpTurnSpec{}, false
	}
	spec.Args = append([]string(nil), spec.Args...)
	return spec, true
}
