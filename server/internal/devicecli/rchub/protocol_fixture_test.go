// 验证代码（S1 协议 fixture 解析/校验测试），不是 hub 业务实现。
// 契约来源：docs/engineering/rc-hub-protocol.md + docs/engineering/testdata/rc-hub/{spec,fixtures}.json
package rchub

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const rcHubProtocolDoc = "../../../../docs/engineering/rc-hub-protocol.md"

func fixtureDir() string {
	return filepath.Join("..", "..", "..", "..", "docs", "engineering", "testdata", "rc-hub")
}

type specDoc struct {
	Protocol              string            `json:"protocol"`
	ProtocolVersion       int               `json:"protocolVersion"`
	HubVersionFixture     string            `json:"hubVersionFixture"`
	BinaryNames           map[string]string `json:"binaryNames"`
	Env                   map[string]string `json:"env"`
	AllowedSubscriptions  []string          `json:"allowedSubscriptions"`
	AgentsbbSubscriptions []string          `json:"agentsbbSubscriptions"`
	XuangeneSubscriptions []string          `json:"xuangeneSubscriptions"`
	RPCMethods            []string          `json:"rpcMethods"`
	ControlMethod         string            `json:"controlMethod"`
	ControlOps            []string          `json:"controlOps"`
	ErrorCodes            []string          `json:"errorCodes"`
	ConnectionStates      []string          `json:"connectionStates"`
	DegradeReasons        []string          `json:"degradeReasons"`
	Limits                map[string]int64  `json:"limits"`
	ExitCodes             map[string]int    `json:"exitCodes"`
}

type hubCtx struct {
	AccountKey             string `json:"accountKey"`
	HubVersion             string `json:"hubVersion"`
	HubToken               string `json:"hubToken"`
	HasCurrentToken        bool   `json:"hasCurrentToken"`
	CurrentToken           string `json:"currentToken"`
	State                  string `json:"state"`
	AuthenticatedBefore    bool   `json:"authenticatedBefore"`
	RateLimited            bool   `json:"rateLimited"`
	Draining               bool   `json:"draining"`
	TokenRefreshInProgress bool   `json:"tokenRefreshInProgress"`
}

type expectCase struct {
	OK     bool           `json:"ok"`
	Error  string         `json:"error"`
	Close  bool           `json:"close"`
	Data   map[string]any `json:"data"`
	Result map[string]any `json:"result"`
}

type syntheticCase struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
}

type helloCase struct {
	Name   string          `json:"name"`
	Hub    hubCtx          `json:"hub"`
	Frame  json.RawMessage `json:"frame"`
	Expect expectCase      `json:"expect"`
}

type rpcCase struct {
	Name      string          `json:"name"`
	Hub       hubCtx          `json:"hub"`
	Frame     json.RawMessage `json:"frame"`
	Synthetic *syntheticCase  `json:"synthetic"`
	Expect    expectCase      `json:"expect"`
}

type controlCase struct {
	Name   string          `json:"name"`
	Hub    hubCtx          `json:"hub"`
	Frame  json.RawMessage `json:"frame"`
	Expect expectCase      `json:"expect"`
}

type rawFrameCase struct {
	Name      string         `json:"name"`
	Raw       string         `json:"raw"`
	Synthetic *syntheticCase `json:"synthetic"`
	Expect    expectCase     `json:"expect"`
}

type fixtureEvent struct {
	Name  string          `json:"name"`
	Frame json.RawMessage `json:"frame"`
}

type fixtureError struct {
	Name  string          `json:"name"`
	Frame json.RawMessage `json:"frame"`
}

type vectorCase struct {
	Name       string `json:"name"`
	AppKey     string `json:"appKey"`
	UserID     string `json:"userId"`
	AccountKey string `json:"accountKey"`
}

type fixtureDoc struct {
	Protocol        string                     `json:"protocol"`
	ProtocolVersion int                        `json:"protocolVersion"`
	HubTokenFixture string                     `json:"hubTokenFixture"`
	Vectors         []vectorCase               `json:"vectors"`
	Hello           []helloCase                `json:"hello"`
	RPC             []rpcCase                  `json:"rpc"`
	Control         []controlCase              `json:"control"`
	RawFrames       []rawFrameCase             `json:"raw_frames"`
	Responses       map[string]json.RawMessage `json:"responses"`
	Events          []fixtureEvent             `json:"events"`
	Errors          []fixtureError             `json:"errors"`
	Status          json.RawMessage            `json:"status"`
	HubJSON         json.RawMessage            `json:"hub_json"`
	HubMeta         struct {
		ExitCodes      map[string]int `json:"exitCodes"`
		PipePrefix     string         `json:"pipePrefix"`
		UnixSocketName string         `json:"unixSocketName"`
		Files          []string       `json:"files"`
	} `json:"hub_meta"`
}

func loadContracts(t *testing.T) (specDoc, fixtureDoc, string) {
	t.Helper()
	var spec specDoc
	readJSON(t, filepath.Join(fixtureDir(), "spec.json"), &spec)
	var fx fixtureDoc
	readJSON(t, filepath.Join(fixtureDir(), "fixtures.json"), &fx)
	docBytes, err := os.ReadFile(rcHubProtocolDoc)
	if err != nil {
		t.Fatalf("read protocol doc: %v", err)
	}
	return spec, fx, string(docBytes)
}

func readJSON(t *testing.T, path string, dst any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
}

func accountKeyOf(appKey, userID string) string {
	sum := sha256.Sum256(append(append([]byte(appKey), 0x00), []byte(userID)...))
	return hex.EncodeToString(sum[:])[:16]
}

func decodeLine(raw []byte, frameMax int) (map[string]any, string) {
	r := bytes.TrimSuffix(raw, []byte("\n"))
	r = bytes.TrimSuffix(r, []byte("\r"))
	if len(r) > frameMax {
		return nil, "frame_too_large"
	}
	if !utf8.Valid(r) {
		return nil, "invalid_params"
	}
	dec := json.NewDecoder(bytes.NewReader(r))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, "invalid_params"
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, "invalid_params"
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, "invalid_params"
	}
	return obj, ""
}

func intField(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case float64:
		if n != float64(int64(n)) {
			return 0, false
		}
		return int64(n), true
	case int:
		return int64(n), true
	case int64:
		return n, true
	default:
		return 0, false
	}
}

func strField(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func objField(v any) (map[string]any, bool) {
	obj, ok := v.(map[string]any)
	return obj, ok
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func isRequestShape(frame map[string]any) bool {
	if _, has := frame["event"]; has {
		return false
	}
	for _, k := range []string{"result", "error"} {
		if _, has := frame[k]; has {
			return false
		}
	}
	return true
}

type outcome struct {
	Code   string
	Close  bool
	Data   map[string]any
	Result map[string]any
	HasRes bool
}

func errOut(code string, closeConn bool) outcome {
	return outcome{Code: code, Close: closeConn}
}

func validateHello(frame map[string]any, ctx hubCtx, spec specDoc, allowed map[string]bool) outcome {
	if !isRequestShape(frame) {
		return errOut("invalid_params", true)
	}
	id, ok := intField(frame["id"])
	if !ok || id < 1 || id > spec.Limits["idMax"] {
		return errOut("invalid_params", true)
	}
	method, ok := strField(frame["method"])
	if !ok || method == "" {
		return errOut("invalid_params", true)
	}
	if ctx.AuthenticatedBefore && method == "hello" {
		return errOut("duplicate_hello", true)
	}
	if method != "hello" {
		if !ctx.AuthenticatedBefore {
			return errOut("auth_required", true)
		}
		return errOut("internal", false)
	}
	if ctx.Draining {
		return errOut("hub_busy", true)
	}
	if ctx.RateLimited {
		return errOut("rate_limited", true)
	}
	params, ok := objField(frame["params"])
	if !ok {
		return errOut("invalid_params", true)
	}
	pv, ok := intField(params["protocolVersion"])
	if !ok {
		return errOut("invalid_params", true)
	}
	if pv != int64(spec.ProtocolVersion) {
		return outcome{
			Code:  "protocol_mismatch",
			Close: true,
			Data: map[string]any{
				"protocolVersion":          pv,
				"hubVersion":               ctx.HubVersion,
				"supportedProtocolVersion": spec.ProtocolVersion,
			},
		}
	}
	client, ok := objField(params["client"])
	if !ok {
		return errOut("invalid_params", true)
	}
	name, ok1 := strField(client["name"])
	version, ok2 := strField(client["version"])
	pid, ok3 := intField(client["pid"])
	maxClient := int(spec.Limits["clientFieldMaxChars"])
	if !ok1 || !ok2 || !ok3 || runeLen(name) < 1 || runeLen(name) > maxClient ||
		runeLen(version) < 1 || runeLen(version) > maxClient || pid < 1 {
		return errOut("invalid_params", true)
	}
	appKey, ok1 := strField(params["appKey"])
	userID, ok2 := strField(params["userId"])
	token, ok3 := strField(params["token"])
	auth, ok4 := strField(params["auth"])
	if !ok1 || !ok2 || !ok3 || !ok4 || appKey == "" || userID == "" || token == "" || auth == "" {
		return errOut("invalid_params", true)
	}
	var subscribe []string
	if rawSub, exists := params["subscribe"]; exists {
		arr, ok := rawSub.([]any)
		if !ok || len(arr) > int(spec.Limits["subscribeMaxItems"]) {
			return errOut("invalid_params", true)
		}
		for _, item := range arr {
			s, ok := strField(item)
			if !ok || runeLen(s) < 1 || runeLen(s) > int(spec.Limits["subscribeItemMaxChars"]) {
				return errOut("invalid_params", true)
			}
			subscribe = append(subscribe, s)
		}
	}
	if accountKeyOf(appKey, userID) != ctx.AccountKey {
		return errOut("account_mismatch", true)
	}
	if subtle.ConstantTimeCompare([]byte(auth), []byte(ctx.HubToken)) != 1 {
		return errOut("unauthorized", true)
	}
	for _, s := range subscribe {
		if !allowed[s] {
			return errOut("invalid_params", true)
		}
	}
	connState := ctx.State
	if ctx.HasCurrentToken && token != ctx.CurrentToken {
		if ctx.State == "auth_failed" || ctx.State == "disconnected" {
			connState = "connecting"
		}
	}
	if connState == "" {
		connState = "connecting"
	}
	return outcome{
		Code: "",
		Result: map[string]any{
			"protocolVersion": spec.ProtocolVersion,
			"hubVersion":      ctx.HubVersion,
			"userId":          userID,
			"connectionState": connState,
		},
		HasRes: true,
	}
}

func validateControl(frame map[string]any, ctx hubCtx, spec specDoc, ops map[string]bool) outcome {
	if !isRequestShape(frame) {
		return errOut("invalid_params", true)
	}
	id, ok := intField(frame["id"])
	if !ok || id < 1 || id > spec.Limits["idMax"] {
		return errOut("invalid_params", true)
	}
	method, ok := strField(frame["method"])
	if !ok || method != "control" {
		return errOut("invalid_params", true)
	}
	if ctx.AuthenticatedBefore {
		return errOut("unsupported_method", false)
	}
	if ctx.RateLimited {
		return errOut("rate_limited", true)
	}
	params, ok := objField(frame["params"])
	if !ok {
		return errOut("invalid_params", true)
	}
	auth, ok := strField(params["auth"])
	if !ok || auth == "" {
		return errOut("invalid_params", true)
	}
	op, ok := strField(params["op"])
	if !ok || op == "" {
		return errOut("invalid_params", true)
	}
	if subtle.ConstantTimeCompare([]byte(auth), []byte(ctx.HubToken)) != 1 {
		return errOut("unauthorized", true)
	}
	if !ops[op] {
		return errOut("unsupported_method", false)
	}
	return outcome{Code: "", Result: map[string]any{"ok": true}, HasRes: true}
}

func validJSONObjectContent(s string, maxBytes int) bool {
	if s == "" || len(s) > maxBytes {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return false
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return false
	}
	_, ok := v.(map[string]any)
	return ok
}

func validateRPC(frame map[string]any, ctx hubCtx, spec specDoc, allowed map[string]bool, methods map[string]bool) outcome {
	if !isRequestShape(frame) {
		return errOut("invalid_params", false)
	}
	id, ok := intField(frame["id"])
	if !ok || id < 1 || id > spec.Limits["idMax"] {
		return errOut("invalid_params", false)
	}
	method, ok := strField(frame["method"])
	if !ok || method == "" {
		return errOut("invalid_params", false)
	}
	if !ctx.AuthenticatedBefore {
		return errOut("auth_required", true)
	}
	if method == "hello" {
		return errOut("duplicate_hello", true)
	}
	if !methods[method] {
		return errOut("unsupported_method", false)
	}
	params := map[string]any{}
	if raw, exists := frame["params"]; exists {
		p, ok := objField(raw)
		if !ok {
			return errOut("invalid_params", false)
		}
		params = p
	}
	switch method {
	case "ping":
		return outcome{Code: "", Result: map[string]any{"ok": true}, HasRes: true}
	case "sendPrivate":
		return validateSend(params, ctx, spec, allowed, true)
	case "sendMessageTo":
		return validateSend(params, ctx, spec, allowed, false)
	case "updateToken":
		appKey, ok1 := strField(params["appKey"])
		userID, ok2 := strField(params["userId"])
		token, ok3 := strField(params["token"])
		if !ok1 || !ok2 || !ok3 || appKey == "" || userID == "" || token == "" {
			return errOut("invalid_params", false)
		}
		allowedState := ctx.State == "auth_failed" || ctx.State == "disconnected" ||
			(ctx.State == "connecting" && ctx.TokenRefreshInProgress)
		if !allowedState {
			return errOut("invalid_params", false)
		}
		if accountKeyOf(appKey, userID) != ctx.AccountKey {
			return errOut("account_mismatch", false)
		}
		changed := token != ctx.CurrentToken
		return outcome{
			Code: "",
			Result: map[string]any{
				"ok":              true,
				"changed":         changed,
				"connectionState": "connecting",
			},
			HasRes: true,
		}
	default:
		return errOut("unsupported_method", false)
	}
}

func validateSend(params map[string]any, ctx hubCtx, spec specDoc, allowed map[string]bool, private bool) outcome {
	objectName, ok := strField(params["objectName"])
	if !ok || !allowed[objectName] {
		return errOut("invalid_params", false)
	}
	content, ok := strField(params["content"])
	if !ok || !validJSONObjectContent(content, int(spec.Limits["contentMaxBytes"])) {
		return errOut("invalid_params", false)
	}
	if private {
		toUserID, ok := strField(params["toUserId"])
		if !ok || runeLen(toUserID) < 1 || runeLen(toUserID) > int(spec.Limits["toUserIdMaxChars"]) {
			return errOut("invalid_params", false)
		}
	} else {
		convType, ok := intField(params["conversationType"])
		if !ok || (convType != 1 && convType != 3 && convType != 4) {
			return errOut("invalid_params", false)
		}
		targetID, ok := strField(params["targetId"])
		if !ok || runeLen(targetID) < 1 || runeLen(targetID) > int(spec.Limits["targetIdMaxChars"]) {
			return errOut("invalid_params", false)
		}
	}
	if ctx.State != "connected" {
		return errOut("bridge_unavailable", false)
	}
	return outcome{Code: "", Result: map[string]any{"ok": true}, HasRes: true}
}

func checkForbidden(v any, path string, found *[]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			lk := strings.ToLower(k)
			if lk == "token" || lk == "appkey" || lk == "auth" || lk == "authorization" {
				*found = append(*found, path+"."+k)
			}
			checkForbidden(child, path+"."+k, found)
		}
	case []any:
		for i, child := range x {
			checkForbidden(child, fmt.Sprintf("%s[%d]", path, i), found)
		}
	}
}

func mustNoSecrets(t *testing.T, name string, v any) {
	t.Helper()
	var found []string
	checkForbidden(v, "$", &found)
	if len(found) > 0 {
		t.Fatalf("%s leaks forbidden keys: %s", name, strings.Join(found, ", "))
	}
}

func toSet(items []string) map[string]bool {
	set := make(map[string]bool, len(items))
	for _, s := range items {
		set[s] = true
	}
	return set
}

func TestSpecFrozenConstants(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	if spec.Protocol != "rc-hub-protocol" || spec.ProtocolVersion != 1 {
		t.Fatalf("protocol header drift: %q version %d", spec.Protocol, spec.ProtocolVersion)
	}
	if spec.HubVersionFixture != "2.0.0" {
		t.Fatalf("hubVersionFixture=%q", spec.HubVersionFixture)
	}
	wantBins := map[string]string{"hub": "agentsbb-rc-hub", "bridge": "agentsbb-rongcloud-bridge"}
	if !reflect.DeepEqual(spec.BinaryNames, wantBins) {
		t.Fatalf("binaryNames drift: %v", spec.BinaryNames)
	}
	wantEnv := map[string]string{
		"hubDir":             "RC_HUB_DIR",
		"agentsbbSwitch":     "AGENTSBB_RC_HUB",
		"xuangeneSwitch":     "XUANGENE_RC_HUB",
		"agentsbbHubPath":    "AGENTSBB_RC_HUB_PATH",
		"xuangeneHubPath":    "XUANGENE_RC_HUB_PATH",
		"agentsbbBridgePath": "AGENTSBB_BRIDGE_PATH",
		"xuangeneBridgePath": "XUANGENE_BRIDGE_PATH",
	}
	if !reflect.DeepEqual(spec.Env, wantEnv) {
		t.Fatalf("env names drift: %v", spec.Env)
	}
	wantAllowed := []string{
		"RC:TxtMsg", "command", "card_message", "card_update", "card_action",
		"chat_stream", "chat_stream_chunk", "chat_stop", "chat_stop_result",
		"file_message", "xuangene_team",
	}
	if !reflect.DeepEqual(spec.AllowedSubscriptions, wantAllowed) {
		t.Fatalf("allowedSubscriptions drift: %v", spec.AllowedSubscriptions)
	}
	if want := wantAllowed[:10]; !reflect.DeepEqual(spec.AgentsbbSubscriptions, want) {
		t.Fatalf("agentsbbSubscriptions drift: %v", spec.AgentsbbSubscriptions)
	}
	if !reflect.DeepEqual(spec.XuangeneSubscriptions, []string{"xuangene_team"}) {
		t.Fatalf("xuangeneSubscriptions drift: %v", spec.XuangeneSubscriptions)
	}
	if !reflect.DeepEqual(spec.RPCMethods, []string{"ping", "sendPrivate", "sendMessageTo", "updateToken"}) {
		t.Fatalf("rpcMethods drift: %v", spec.RPCMethods)
	}
	if spec.ControlMethod != "control" || !reflect.DeepEqual(spec.ControlOps, []string{"status", "shutdown"}) {
		t.Fatalf("control method/ops drift: %q %v", spec.ControlMethod, spec.ControlOps)
	}
	wantErrors := []string{
		"unauthorized", "protocol_mismatch", "account_mismatch",
		"unsupported_method", "invalid_params", "frame_too_large", "bridge_unavailable",
		"bridge_timeout", "rate_limited", "slow_client", "internal",
		"auth_required", "duplicate_hello", "hub_busy",
	}
	if !reflect.DeepEqual(spec.ErrorCodes, wantErrors) {
		t.Fatalf("errorCodes drift: %v", spec.ErrorCodes)
	}
	if !reflect.DeepEqual(spec.ConnectionStates, []string{"connected", "connecting", "disconnected", "auth_failed"}) {
		t.Fatalf("connectionStates drift: %v", spec.ConnectionStates)
	}
	if !reflect.DeepEqual(spec.DegradeReasons, []string{
		"disabled", "no_credentials", "unbound_unihub", "hub_unavailable",
		"protocol_mismatch", "token_rejected", "unified_account_false", "invalid_config",
	}) {
		t.Fatalf("degradeReasons drift: %v", spec.DegradeReasons)
	}
	wantLimits := map[string]int64{
		"frameMaxBytes": 1048576, "contentMaxBytes": 262144,
		"subscribeMaxItems": 64, "subscribeItemMaxChars": 64,
		"handshakeTimeoutMs": 5000, "attachTimeoutMs": 2000, "ensureTimeoutMs": 10000,
		"rpcTimeoutMs": 10000, "controlStopTimeoutMs": 5000, "idleTimeoutSec": 60,
		"clientsMax": 64, "eventQueueMax": 512, "sendQueueMax": 32,
		"idMax": 9007199254740991, "toUserIdMaxChars": 128, "targetIdMaxChars": 128, "clientFieldMaxChars": 64,
	}
	if !reflect.DeepEqual(spec.Limits, wantLimits) {
		t.Fatalf("limits drift: %v", spec.Limits)
	}
	if !reflect.DeepEqual(spec.ExitCodes, map[string]int{"ok": 0, "error": 1, "usage": 2, "lockHeld": 3}) {
		t.Fatalf("exitCodes drift: %v", spec.ExitCodes)
	}
	if fx.Protocol != "rc-hub-fixtures" || fx.ProtocolVersion != 1 || fx.HubTokenFixture != "hub-secret-fixture" {
		t.Fatalf("fixtures header drift: %q v%d", fx.Protocol, fx.ProtocolVersion)
	}
	if !reflect.DeepEqual(fx.HubMeta.ExitCodes, spec.ExitCodes) {
		t.Fatalf("hub_meta.exitCodes disagree with spec")
	}
}

func TestAccountKeyVectors(t *testing.T) {
	_, fx, _ := loadContracts(t)
	want := map[string]string{
		"basic":               "9faddc07c7df4573",
		"no-trim-no-casefold": "07201ac6fe21ffa3",
		"case-sensitive":      "ee5b52bc7b74207f",
	}
	if len(fx.Vectors) != len(want) {
		t.Fatalf("vector count=%d, want %d", len(fx.Vectors), len(want))
	}
	for _, v := range fx.Vectors {
		got := accountKeyOf(v.AppKey, v.UserID)
		if got != v.AccountKey {
			t.Errorf("%s: computed %s, fixture %s", v.Name, got, v.AccountKey)
		}
		if exp, ok := want[v.Name]; !ok || got != exp {
			t.Errorf("%s: computed %s, frozen %s (present=%v)", v.Name, got, exp, ok)
		}
	}
	if accountKeyOf("test-appkey", " U_1001") == accountKeyOf("test-appkey", "u_1001") {
		t.Fatal("accountKey must be case-sensitive and trim-free")
	}
}

func TestProtocolDocumentContainsFrozenContract(t *testing.T) {
	spec, _, doc := loadContracts(t)
	needles := append([]string{}, spec.ErrorCodes...)
	needles = append(needles, spec.AllowedSubscriptions...)
	needles = append(needles, spec.RPCMethods...)
	needles = append(needles, spec.ControlMethod)
	needles = append(needles, spec.ControlOps...)
	for _, v := range spec.BinaryNames {
		needles = append(needles, v)
	}
	for _, v := range spec.Env {
		needles = append(needles, v)
	}
	needles = append(needles,
		"sha256(appKey + 0x00 + userId)[:16]",
		"1,048,576", "262144", "supportedProtocolVersion",
		"agentsbb-rc-hub serve --dir", "hub.lock", "hub.json", "hub.token", "hub.log",
		"0700", "0600", "SO_PEERCRED", "ImpersonateNamedPipeClient",
		"go-winio", "golang.org/x/sys/unix",
		"AGENTSBB_RC_HUB", "XUANGENE_RC_HUB", "hub_busy",
	)
	for _, n := range needles {
		if !strings.Contains(doc, n) {
			t.Errorf("protocol doc missing frozen literal %q", n)
		}
	}
}

func TestHelloFixtures(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	allowed := toSet(spec.AllowedSubscriptions)
	if len(fx.Hello) == 0 {
		t.Fatal("no hello fixtures")
	}
	for _, c := range fx.Hello {
		t.Run(c.Name, func(t *testing.T) {
			frame, code := decodeLine(c.Frame, int(spec.Limits["frameMaxBytes"]))
			if code != "" {
				t.Fatalf("fixture frame failed to decode: %s", code)
			}
			got := validateHello(frame, c.Hub, spec, allowed)
			if c.Expect.OK {
				if got.Code != "" {
					t.Fatalf("expected ok, got %s", got.Code)
				}
				for k, wantVal := range c.Expect.Result {
					if !reflect.DeepEqual(got.Result[k], wantVal) {
						t.Fatalf("result[%s]=%v, want %v", k, got.Result[k], wantVal)
					}
				}
				return
			}
			if got.Code != c.Expect.Error {
				t.Fatalf("error=%q, want %q", got.Code, c.Expect.Error)
			}
			if got.Close != c.Expect.Close {
				t.Fatalf("close=%v, want %v", got.Close, c.Expect.Close)
			}
			if len(c.Expect.Data) > 0 {
				if !reflect.DeepEqual(got.Data, map[string]any{
					"protocolVersion":          int64(2),
					"hubVersion":               "2.0.0",
					"supportedProtocolVersion": 1,
				}) {
					t.Fatalf("protocol_mismatch data=%v", got.Data)
				}
			}
		})
	}
}

func TestRPCFixtures(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	allowed := toSet(spec.AllowedSubscriptions)
	methods := toSet(spec.RPCMethods)
	if len(fx.RPC) == 0 {
		t.Fatal("no rpc fixtures")
	}
	for _, c := range fx.RPC {
		t.Run(c.Name, func(t *testing.T) {
			frame, code := decodeLine(c.Frame, int(spec.Limits["frameMaxBytes"]))
			if code != "" {
				t.Fatalf("fixture frame failed to decode: %s", code)
			}
			if c.Synthetic != nil {
				if c.Synthetic.Kind != "content_over_max" {
					t.Fatalf("unknown synthetic kind %q", c.Synthetic.Kind)
				}
				params := frame["params"].(map[string]any)
				params["content"] = `{"p":"` + strings.Repeat("a", int(spec.Limits["contentMaxBytes"])) + `"}`
			}
			got := validateRPC(frame, c.Hub, spec, allowed, methods)
			if c.Expect.OK {
				if got.Code != "" {
					t.Fatalf("expected ok, got %s", got.Code)
				}
				if !got.HasRes || len(c.Expect.Result) != 0 {
					for k, wantVal := range c.Expect.Result {
						if !reflect.DeepEqual(got.Result[k], wantVal) {
							t.Fatalf("result[%s]=%v, want %v", k, got.Result[k], wantVal)
						}
					}
				}
				for k, wantVal := range c.Expect.Result {
					if !reflect.DeepEqual(got.Result[k], wantVal) {
						t.Fatalf("result[%s]=%v, want %v", k, got.Result[k], wantVal)
					}
				}
				return
			}
			if got.Code != c.Expect.Error {
				t.Fatalf("error=%q, want %q", got.Code, c.Expect.Error)
			}
			if got.Close != c.Expect.Close {
				t.Fatalf("close=%v, want %v", got.Close, c.Expect.Close)
			}
		})
	}
}

func TestControlFixtures(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	ops := toSet(spec.ControlOps)
	if len(fx.Control) == 0 {
		t.Fatal("no control fixtures")
	}
	for _, c := range fx.Control {
		t.Run(c.Name, func(t *testing.T) {
			frame, code := decodeLine(c.Frame, int(spec.Limits["frameMaxBytes"]))
			if code != "" {
				t.Fatalf("fixture frame failed to decode: %s", code)
			}
			if method, _ := strField(frame["method"]); method != spec.ControlMethod {
				t.Fatalf("control fixture method=%v, want %s", frame["method"], spec.ControlMethod)
			}
			got := validateControl(frame, c.Hub, spec, ops)
			if c.Expect.OK {
				if got.Code != "" {
					t.Fatalf("expected ok, got %s", got.Code)
				}
				return
			}
			if got.Code != c.Expect.Error {
				t.Fatalf("error=%q, want %q", got.Code, c.Expect.Error)
			}
			if got.Close != c.Expect.Close {
				t.Fatalf("close=%v, want %v", got.Close, c.Expect.Close)
			}
		})
	}
}

func TestRawFrameFixtures(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	maxBytes := int(spec.Limits["frameMaxBytes"])
	for _, c := range fx.RawFrames {
		t.Run(c.Name, func(t *testing.T) {
			var raw []byte
			if c.Synthetic != nil {
				if c.Synthetic.Kind != "bytes_over_max" {
					t.Fatalf("unknown synthetic kind %q", c.Synthetic.Kind)
				}
				raw = []byte(strings.Repeat("a", maxBytes+1))
			} else {
				raw = []byte(c.Raw)
			}
			_, code := decodeLine(raw, maxBytes)
			if code != c.Expect.Error {
				t.Fatalf("error=%q, want %q", code, c.Expect.Error)
			}
			if !c.Expect.Close {
				t.Fatalf("raw frame fixtures must expect close")
			}
		})
	}
}

func TestResponseFixtures(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	states := toSet(spec.ConnectionStates)
	maxBytes := int(spec.Limits["frameMaxBytes"])
	if len(fx.Responses) == 0 {
		t.Fatal("no response fixtures")
	}
	for name, raw := range fx.Responses {
		t.Run(name, func(t *testing.T) {
			frame, code := decodeLine(raw, maxBytes)
			if code != "" {
				t.Fatalf("decode: %s", code)
			}
			if _, ok := intField(frame["id"]); !ok {
				t.Fatal("response missing integer id")
			}
			if _, hasErr := frame["error"]; hasErr {
				t.Fatal("response fixture must be a success response")
			}
			result, ok := objField(frame["result"])
			if !ok {
				t.Fatal("response missing result object")
			}
			mustNoSecrets(t, name, frame)
			switch name {
			case "hello_ok":
				pv, ok := intField(result["protocolVersion"])
				if !ok || pv != int64(spec.ProtocolVersion) {
					t.Fatalf("hello result protocolVersion=%v", result["protocolVersion"])
				}
				if s, ok := strField(result["hubVersion"]); !ok || s == "" {
					t.Fatal("hello result hubVersion missing")
				}
				if s, ok := strField(result["userId"]); !ok || s == "" {
					t.Fatal("hello result userId missing")
				}
				if s, ok := strField(result["connectionState"]); !ok || !states[s] {
					t.Fatalf("hello result connectionState=%v", result["connectionState"])
				}
			case "updateToken_changed", "updateToken_same":
				if b, ok := result["ok"].(bool); !ok || !b {
					t.Fatal("updateToken result ok missing")
				}
				if _, ok := result["changed"].(bool); !ok {
					t.Fatal("updateToken result changed missing")
				}
				if s, ok := strField(result["connectionState"]); !ok || !states[s] {
					t.Fatalf("updateToken result connectionState=%v", result["connectionState"])
				}
			case "control_status_ok":
				validateStatusShape(t, result, spec, fx)
			case "control_shutdown_ok":
				if b, ok := result["ok"].(bool); !ok || !b {
					t.Fatal("control shutdown result ok missing")
				}
			default:
				if b, ok := result["ok"].(bool); !ok || !b {
					t.Fatalf("result ok missing for %s", name)
				}
			}
		})
	}
}

func TestErrorFixturesCoverAllCodes(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	allowedCodes := toSet(spec.ErrorCodes)
	maxBytes := int(spec.Limits["frameMaxBytes"])
	seen := map[string]bool{}
	for _, c := range fx.Errors {
		t.Run(c.Name, func(t *testing.T) {
			frame, code := decodeLine(c.Frame, maxBytes)
			if code != "" {
				t.Fatalf("decode: %s", code)
			}
			errObj, ok := objField(frame["error"])
			if !ok {
				t.Fatal("missing error object")
			}
			gotCode, ok := strField(errObj["code"])
			if !ok || !allowedCodes[gotCode] {
				t.Fatalf("error code %q not in spec", gotCode)
			}
			if gotCode != c.Name {
				t.Fatalf("fixture name %q != code %q", c.Name, gotCode)
			}
			if msg, ok := strField(errObj["message"]); !ok || msg == "" {
				t.Fatal("error message missing")
			}
			if gotCode == "protocol_mismatch" {
				data, ok := objField(errObj["data"])
				if !ok {
					t.Fatal("protocol_mismatch missing data")
				}
				pv, ok1 := intField(data["protocolVersion"])
				sv, ok3 := intField(data["supportedProtocolVersion"])
				hv, ok2 := strField(data["hubVersion"])
				if !ok1 || !ok2 || !ok3 || pv != 2 || sv != int64(spec.ProtocolVersion) || hv == "" {
					t.Fatalf("protocol_mismatch data invalid: %v", data)
				}
			}
			mustNoSecrets(t, c.Name, frame)
			seen[gotCode] = true
		})
	}
	for _, code := range spec.ErrorCodes {
		if !seen[code] {
			t.Errorf("no error fixture for code %q", code)
		}
	}
}

func TestEventFixtures(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	allowed := toSet(spec.AllowedSubscriptions)
	states := toSet(spec.ConnectionStates)
	maxBytes := int(spec.Limits["frameMaxBytes"])
	if len(fx.Events) == 0 {
		t.Fatal("no event fixtures")
	}
	for _, c := range fx.Events {
		t.Run(c.Name, func(t *testing.T) {
			frame, code := decodeLine(c.Frame, maxBytes)
			if code != "" {
				t.Fatalf("decode: %s", code)
			}
			mustNoSecrets(t, c.Name, frame)
			if _, hasID := frame["id"]; hasID {
				t.Fatal("event frame must not carry request id")
			}
			event, ok := strField(frame["event"])
			if !ok {
				t.Fatal("event field missing")
			}
			params, ok := objField(frame["params"])
			if !ok {
				t.Fatal("event params missing")
			}
			switch event {
			case "message":
				objName, ok := strField(params["objectName"])
				if !ok || !allowed[objName] {
					t.Fatalf("message objectName=%v not allowlisted", params["objectName"])
				}
				if s, ok := strField(params["fromUserId"]); !ok || s == "" {
					t.Fatal("message fromUserId missing")
				}
				if _, ok := strField(params["targetId"]); !ok {
					t.Fatal("message targetId missing")
				}
				if _, ok := intField(params["conversationType"]); !ok {
					t.Fatal("message conversationType missing")
				}
				content, ok := strField(params["content"])
				if !ok || content == "" {
					t.Fatal("message content must be a non-empty raw JSON string")
				}
				if !validJSONObjectContent(content, int(spec.Limits["contentMaxBytes"])) {
					t.Fatalf("message content is not a JSON object string: %q", content)
				}
				if c.Name == "message-xuangene-team" && !strings.Contains(content, `"kind":"team"`) {
					t.Fatalf("xuangene_team envelope not preserved in content: %q", content)
				}
				ts, ok := strField(params["receivedAt"])
				if !ok {
					t.Fatal("message receivedAt missing")
				}
				if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
					t.Fatalf("message receivedAt invalid: %v", err)
				}
				if v, exists := params["messageUId"]; exists {
					if _, ok := strField(v); !ok {
						t.Fatal("messageUId must be a string when present")
					}
				}
				if v, exists := params["toUserId"]; exists {
					if _, ok := strField(v); !ok {
						t.Fatal("toUserId must be a string when present")
					}
				}
			case "connection":
				state, ok := strField(params["state"])
				if !ok || !states[state] {
					t.Fatalf("connection state=%v", params["state"])
				}
				ts, ok := strField(params["at"])
				if !ok {
					t.Fatal("connection at missing")
				}
				if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
					t.Fatalf("connection at invalid: %v", err)
				}
				if state == "connected" {
					if s, ok := strField(params["selfUserId"]); !ok || s == "" {
						t.Fatal("connected event must carry selfUserId")
					}
				}
				if v, exists := params["reason"]; exists {
					if _, ok := strField(v); !ok {
						t.Fatal("connection reason must be a string")
					}
				}
				if v, exists := params["code"]; exists {
					if _, ok := intField(v); !ok {
						t.Fatal("connection code must be an integer")
					}
				}
			default:
				t.Fatalf("unknown event %q", event)
			}
		})
	}
}

func validateStatusShape(t *testing.T, status map[string]any, spec specDoc, fx fixtureDoc) {
	t.Helper()
	allowed := toSet(spec.AllowedSubscriptions)
	states := toSet(spec.ConnectionStates)
	if b, ok := status["running"].(bool); !ok || !b {
		t.Fatal("status.running must be true")
	}
	if pid, ok := intField(status["pid"]); !ok || pid <= 0 {
		t.Fatal("status.pid invalid")
	}
	acctKey := fx.Vectors[0].AccountKey
	endpoint, ok := strField(status["endpoint"])
	if !ok || endpoint != fx.HubMeta.PipePrefix+acctKey {
		t.Fatalf("status.endpoint=%q, want prefix %q + accountKey", endpoint, fx.HubMeta.PipePrefix)
	}
	exe, ok := strField(status["executable"])
	if !ok || !strings.Contains(exe, spec.BinaryNames["hub"]) {
		t.Fatalf("status.executable=%q", exe)
	}
	if v, ok := strField(status["hubVersion"]); !ok || v != spec.HubVersionFixture {
		t.Fatalf("status.hubVersion=%v", status["hubVersion"])
	}
	if pv, ok := intField(status["protocolVersion"]); !ok || pv != int64(spec.ProtocolVersion) {
		t.Fatalf("status.protocolVersion=%v", status["protocolVersion"])
	}
	if v, ok := strField(status["userId"]); !ok || v == "" {
		t.Fatal("status.userId missing")
	}
	if v, ok := strField(status["connectionState"]); !ok || !states[v] {
		t.Fatalf("status.connectionState=%v", status["connectionState"])
	}
	clients, ok := status["clients"].([]any)
	if !ok {
		t.Fatal("status.clients missing")
	}
	for _, rawClient := range clients {
		client, ok := objField(rawClient)
		if !ok {
			t.Fatal("client entry not object")
		}
		if s, ok := strField(client["name"]); !ok || s == "" {
			t.Fatal("client.name missing")
		}
		if s, ok := strField(client["version"]); !ok || s == "" {
			t.Fatal("client.version missing")
		}
		if pid, ok := intField(client["pid"]); !ok || pid <= 0 {
			t.Fatal("client.pid invalid")
		}
		subs, ok := client["subscriptions"].([]any)
		if !ok {
			t.Fatal("client.subscriptions missing")
		}
		for _, s := range subs {
			str, ok := strField(s)
			if !ok || !allowed[str] {
				t.Fatalf("client subscription %v not allowlisted", s)
			}
		}
	}
	counters, ok := objField(status["counters"])
	if !ok {
		t.Fatal("status.counters missing")
	}
	startedAt, ok := strField(counters["startedAt"])
	if !ok {
		t.Fatal("counters.startedAt missing")
	}
	if _, err := time.Parse(time.RFC3339Nano, startedAt); err != nil {
		t.Fatalf("counters.startedAt invalid: %v", err)
	}
	for _, k := range []string{"eventsDispatched", "eventsDroppedUnsubscribed", "eventsDroppedSlow",
		"rpcTotal", "rpcErrors", "bridgeRestarts", "authFailures", "helloTokenKept", "tokenAdopted"} {
		if n, ok := intField(counters[k]); !ok || n < 0 {
			t.Fatalf("counters.%s missing/negative", k)
		}
	}
}

func TestStatusAndHubJSONFixtures(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	maxBytes := int(spec.Limits["frameMaxBytes"])
	allowed := toSet(spec.AllowedSubscriptions)
	states := toSet(spec.ConnectionStates)

	status, code := decodeLine(fx.Status, maxBytes)
	if code != "" {
		t.Fatalf("status decode: %s", code)
	}
	mustNoSecrets(t, "status", status)
	if b, ok := status["running"].(bool); !ok || !b {
		t.Fatal("status.running must be true in fixture")
	}
	if pid, ok := intField(status["pid"]); !ok || pid <= 0 {
		t.Fatal("status.pid invalid")
	}
	acctKey := fx.Vectors[0].AccountKey
	endpoint, ok := strField(status["endpoint"])
	if !ok || endpoint != fx.HubMeta.PipePrefix+acctKey {
		t.Fatalf("status.endpoint=%q, want prefix %q + accountKey", endpoint, fx.HubMeta.PipePrefix)
	}
	exe, ok := strField(status["executable"])
	if !ok || !strings.Contains(exe, spec.BinaryNames["hub"]) {
		t.Fatalf("status.executable=%q", exe)
	}
	if v, ok := strField(status["hubVersion"]); !ok || v != spec.HubVersionFixture {
		t.Fatalf("status.hubVersion=%v", status["hubVersion"])
	}
	if pv, ok := intField(status["protocolVersion"]); !ok || pv != int64(spec.ProtocolVersion) {
		t.Fatalf("status.protocolVersion=%v", status["protocolVersion"])
	}
	if v, ok := strField(status["userId"]); !ok || v == "" {
		t.Fatal("status.userId missing")
	}
	if v, ok := strField(status["connectionState"]); !ok || !states[v] {
		t.Fatalf("status.connectionState=%v", status["connectionState"])
	}
	clients, ok := status["clients"].([]any)
	if !ok || len(clients) == 0 {
		t.Fatal("status.clients missing/empty")
	}
	for _, rawClient := range clients {
		client, ok := objField(rawClient)
		if !ok {
			t.Fatal("client entry not object")
		}
		if s, ok := strField(client["name"]); !ok || s == "" {
			t.Fatal("client.name missing")
		}
		if s, ok := strField(client["version"]); !ok || s == "" {
			t.Fatal("client.version missing")
		}
		if pid, ok := intField(client["pid"]); !ok || pid <= 0 {
			t.Fatal("client.pid invalid")
		}
		subs, ok := client["subscriptions"].([]any)
		if !ok {
			t.Fatal("client.subscriptions missing")
		}
		for _, s := range subs {
			str, ok := strField(s)
			if !ok || !allowed[str] {
				t.Fatalf("client subscription %v not allowlisted", s)
			}
		}
	}
	counters, ok := objField(status["counters"])
	if !ok {
		t.Fatal("status.counters missing")
	}
	startedAt, ok := strField(counters["startedAt"])
	if !ok {
		t.Fatal("counters.startedAt missing")
	}
	if _, err := time.Parse(time.RFC3339Nano, startedAt); err != nil {
		t.Fatalf("counters.startedAt invalid: %v", err)
	}
	for _, k := range []string{"eventsDispatched", "eventsDroppedUnsubscribed", "eventsDroppedSlow",
		"rpcTotal", "rpcErrors", "bridgeRestarts", "authFailures", "helloTokenKept", "tokenAdopted"} {
		if n, ok := intField(counters[k]); !ok || n < 0 {
			t.Fatalf("counters.%s missing/negative", k)
		}
	}

	hubJSON, code := decodeLine(fx.HubJSON, maxBytes)
	if code != "" {
		t.Fatalf("hub_json decode: %s", code)
	}
	mustNoSecrets(t, "hub_json", hubJSON)
	if pv, ok := intField(hubJSON["protocolVersion"]); !ok || pv != int64(spec.ProtocolVersion) {
		t.Fatalf("hub_json.protocolVersion=%v", hubJSON["protocolVersion"])
	}
	if v, ok := strField(hubJSON["hubVersion"]); !ok || v == "" {
		t.Fatal("hub_json.hubVersion missing")
	}
	seenAcct, ok := strField(hubJSON["accountKey"])
	if !ok || seenAcct != acctKey {
		t.Fatalf("hub_json.accountKey=%v, want %s", hubJSON["accountKey"], acctKey)
	}
	if ep, ok := strField(hubJSON["endpoint"]); !ok || ep != endpoint {
		t.Fatal("hub_json.endpoint mismatch")
	}
	if pid, ok := intField(hubJSON["pid"]); !ok || pid <= 0 {
		t.Fatal("hub_json.pid invalid")
	}
	startedAt, ok = strField(hubJSON["startedAt"])
	if !ok {
		t.Fatal("hub_json.startedAt missing")
	}
	if _, err := time.Parse(time.RFC3339Nano, startedAt); err != nil {
		t.Fatalf("hub_json.startedAt invalid: %v", err)
	}
	if _, has := hubJSON["userId"]; has {
		t.Fatal("hub_json must not carry userId")
	}
	if len(hubJSON) > 6 {
		t.Fatalf("hub_json has unexpected fields: %v", hubJSON)
	}

	for _, f := range []string{"hub.lock", "hub.json", "hub.token", "hub.log"} {
		found := false
		for _, got := range fx.HubMeta.Files {
			if got == f {
				found = true
			}
		}
		if !found {
			t.Errorf("hub_meta.files missing %q", f)
		}
	}
	if fx.HubMeta.UnixSocketName != "hub.sock" {
		t.Fatalf("hub_meta.unixSocketName=%q", fx.HubMeta.UnixSocketName)
	}
}
