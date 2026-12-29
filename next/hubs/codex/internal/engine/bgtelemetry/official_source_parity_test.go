package bgtelemetry

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

func TestBgtelemetryArchitectureGuards(t *testing.T) {
	allowedExternal := map[string]bool{
		"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim": true,
		"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona":   true,
		"github.com/Sub2API-Devs/sup2api/next/subhub/kvstore":                       true,
		"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate":  true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk":                        true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1":                     true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/protocol":                         true,
		"github.com/tidwall/gjson":                                                  true,
		"google.golang.org/grpc/codes":                                              true,
		"google.golang.org/grpc/status":                                             true,
	}
	forbiddenImports := map[string]bool{
		"os/exec":            true,
		"crypto/tls":         true,
		"net/http/httptrace": true,
		"net/http/cookiejar": true,
	}
	forbiddenHTTPSelectors := map[string]bool{
		"Client": true, "DefaultClient": true, "Transport": true, "DefaultTransport": true,
		"NewRequest": true, "NewRequestWithContext": true, "Get": true, "Post": true,
		"PostForm": true, "Head": true, "ListenAndServe": true, "Serve": true,
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	prodFiles := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		prodFiles++
		raw, err := os.ReadFile(filepath.Clean(name))
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", name, err)
		}
		lines := bytes.Count(raw, []byte{'\n'})
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			lines++
		}
		if lines >= 380 {
			t.Errorf("production file %s has %d lines (must be < 380)", name, lines)
		}
		f, err := parser.ParseFile(fset, name, raw, 0)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		httpAliases := map[string]bool{}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if forbiddenImports[p] {
				t.Errorf("%s imports netguard-forbidden package %q", name, p)
			}
			if strings.Contains(p, ".") && !allowedExternal[p] {
				t.Errorf("%s imports forbidden external/internal package %q", name, p)
			}
			if p == "net/http" {
				alias := "http"
				if imp.Name != nil && imp.Name.Name != "" {
					alias = imp.Name.Name
				}
				httpAliases[alias] = true
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if ts, isType := n.(*ast.TypeSpec); isType {
				if st, isStruct := ts.Type.(*ast.StructType); isStruct && st.Fields != nil && len(st.Fields.List) > 32 {
					t.Errorf("%s struct %s has %d flat fields (must be <= 32)", name, ts.Name.Name, len(st.Fields.List))
				}
			}
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && httpAliases[id.Name] && forbiddenHTTPSelectors[sel.Sel.Name] {
				t.Errorf("%s uses netguard-forbidden selector %s.%s", name, id.Name, sel.Sel.Name)
			}
			return true
		})
	}
	if prodFiles == 0 {
		t.Fatal("expected non-zero production .go files in internal/bgtelemetry")
	}
}

func locateOfficialCodexRs(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	var candidates []string
	for cur := wd; ; {
		candidates = append(candidates, filepath.Join(cur, "third_party", "openai-codex", "codex-rs"))
		gitPath := filepath.Join(cur, ".git")
		if info, statErr := os.Stat(gitPath); statErr == nil && !info.IsDir() {
			if raw, readErr := os.ReadFile(gitPath); readErr == nil {
				if after, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir:"); ok {
					gitDir := strings.TrimSpace(after)
					if !filepath.IsAbs(gitDir) {
						gitDir = filepath.Join(cur, gitDir)
					}
					mainRepo := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Clean(gitDir))))
					candidates = append(candidates, filepath.Join(mainRepo, "third_party", "openai-codex", "codex-rs"))
				}
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	for _, cand := range candidates {
		if st, statErr := os.Stat(filepath.Join(cand, "analytics", "src", "events.rs")); statErr == nil && !st.IsDir() {
			return cand
		}
	}
	t.Skipf("third_party/openai-codex/codex-rs checkout not present in archive/CI (checked %v)", candidates)
	return ""
}

type rustStructField struct {
	name, typeName        string
	flatten, skipIfAbsent bool
}

type rustParsedStruct struct {
	fields []rustStructField
}

func parseRustSourceStructs(src string) map[string]rustParsedStruct {
	out := make(map[string]rustParsedStruct)
	structHeaderRe := regexp.MustCompile(`(?m)^\s*(?:pub(?:\([^)]*\))?\s+)?struct\s+([A-Za-z0-9_]+)\s*\{`)
	renameRe := regexp.MustCompile(`rename\s*=\s*"([^"]+)"`)
	fieldLineRe := regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?([a-zA-Z0-9_]+)\s*:\s*(.+?)\s*,?\s*$`)

	for _, loc := range structHeaderRe.FindAllStringSubmatchIndex(src, -1) {
		structName := src[loc[2]:loc[3]]
		bodyStart, depth, bodyEnd := loc[1], 1, loc[1]
		for bodyEnd < len(src) && depth > 0 {
			switch src[bodyEnd] {
			case '{':
				depth++
			case '}':
				depth--
			}
			bodyEnd++
		}
		if depth != 0 {
			continue
		}
		var fields []rustStructField
		var pendingFlatten, pendingSkip bool
		var pendingRename string
		for rawLine := range strings.SplitSeq(src[bodyStart:bodyEnd-1], "\n") {
			line := strings.TrimSpace(rawLine)
			if idx := strings.Index(line, "//"); idx >= 0 {
				line = strings.TrimSpace(line[:idx])
			}
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "#[serde(") {
				pendingFlatten = pendingFlatten || strings.Contains(line, "flatten")
				pendingSkip = pendingSkip || strings.Contains(line, "skip_serializing_if")
				if m := renameRe.FindStringSubmatch(line); len(m) == 2 {
					pendingRename = m[1]
				}
				continue
			}
			if strings.HasPrefix(line, "#[") {
				continue
			}
			if m := fieldLineRe.FindStringSubmatch(line); len(m) == 3 {
				fName := cmpStyleOr(pendingRename, m[1])
				fType := strings.TrimSuffix(strings.TrimSpace(m[2]), ",")
				if lastSep := strings.LastIndex(fType, "::"); lastSep >= 0 {
					fType = fType[lastSep+2:]
				}
				fields = append(fields, rustStructField{name: fName, typeName: fType, flatten: pendingFlatten, skipIfAbsent: pendingSkip})
				pendingFlatten, pendingSkip, pendingRename = false, false, ""
			}
		}
		out[structName] = rustParsedStruct{fields: fields}
	}
	return out
}

func cmpStyleOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func expandRustStructFields(structs map[string]rustParsedStruct, name string) (required, all map[string]bool) {
	required, all = make(map[string]bool), make(map[string]bool)
	var walk func(string)
	walk = func(sn string) {
		for _, f := range structs[sn].fields {
			if f.flatten {
				walk(f.typeName)
				continue
			}
			all[f.name] = true
			if !f.skipIfAbsent {
				required[f.name] = true
			}
		}
	}
	walk(name)
	return
}

func parseRustStringConsts(sources ...string) map[string]string {
	out := make(map[string]string)
	re := regexp.MustCompile(`(?s)(?:pub(?:\([^)]*\))?\s+)?const\s+([A-Z0-9_]+)\s*:\s*&str\s*=\s*"([^"]+)"\s*;`)
	for _, src := range sources {
		for _, m := range re.FindAllStringSubmatch(src, -1) {
			out[m[1]] = m[2]
		}
	}
	return out
}

func parseRustF64Slice(block string) []float64 {
	var out []float64
	for _, tok := range regexp.MustCompile(`[0-9][0-9_]*\.[0-9_]+`).FindAllString(block, -1) {
		if v, err := strconv.ParseFloat(strings.ReplaceAll(tok, "_", ""), 64); err == nil {
			out = append(out, v)
		}
	}
	return out
}

func assertJSONKeysMatchRustStruct(t *testing.T, label string, structs map[string]rustParsedStruct, structName string, jsonObj gjson.Result) {
	t.Helper()
	reqKeys, allKeys := expandRustStructFields(structs, structName)
	if len(allKeys) == 0 {
		t.Fatalf("%s: failed to parse Rust struct %s", label, structName)
	}
	gotKeys := make(map[string]bool)
	jsonObj.ForEach(func(k, _ gjson.Result) bool { gotKeys[k.Str] = true; return true })
	for rk := range reqKeys {
		if !gotKeys[rk] {
			t.Fatalf("%s (%s): missing required Rust field %q in %s", label, structName, rk, jsonObj.Raw)
		}
	}
	for gk := range gotKeys {
		if !allKeys[gk] {
			t.Fatalf("%s (%s): extra field %q not in rust-v0.180.0 (Rust=%v)", label, structName, gk, slices.Sorted(maps.Keys(allKeys)))
		}
	}
}

func TestOfficialCodexRs01790SourceParity(t *testing.T) {
	TestOfficialCodexRs01800SourceParity(t)
}

func TestOfficialCodexRs01800SourceParity(t *testing.T) {
	codexRsDir := locateOfficialCodexRs(t)
	readRust := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(codexRsDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(b)
	}

	// 1. STATSIG_DISABLED_METRICS parity.
	namesSrc := readRust("otel/src/metrics/names.rs")
	configSrc := readRust("otel/src/metrics/config.rs")
	constMap := parseRustStringConsts(namesSrc, configSrc)
	mDisabled := regexp.MustCompile(`(?s)STATSIG_DISABLED_METRICS\s*:\s*&\[&str\]\s*=\s*&\[(.*?)\];`).FindStringSubmatch(configSrc)
	if len(mDisabled) != 2 {
		t.Fatal("failed to locate STATSIG_DISABLED_METRICS")
	}
	rustDisabled := make(map[string]bool)
	identRe := regexp.MustCompile(`\b[A-Z][A-Z0-9_]+\b`)
	for rawLine := range strings.SplitSeq(mDisabled[1], "\n") {
		if idx := strings.Index(rawLine, "//"); idx >= 0 {
			rawLine = rawLine[:idx]
		}
		for _, id := range identRe.FindAllString(rawLine, -1) {
			rustDisabled[constMap[id]] = true
		}
	}
	if !maps.Equal(rustDisabled, statsigDisabledMetrics) {
		t.Fatalf("STATSIG_DISABLED_METRICS mismatch: Rust=%v Go=%v",
			slices.Sorted(maps.Keys(rustDisabled)), slices.Sorted(maps.Keys(statsigDisabledMetrics)))
	}

	// 2. Histogram boundaries & OTLP Resource parity.
	clientSrc := readRust("otel/src/metrics/client.rs")
	rustMsBounds := parseRustF64Slice(regexp.MustCompile(`(?s)MILLISECOND_DURATION_BOUNDARIES\s*:\s*&\[f64\]\s*=\s*&\[(.*?)\];`).FindStringSubmatch(clientSrc)[1])
	if !slices.Equal(rustMsBounds, millisecondDurationBoundaries) {
		t.Fatalf("MILLISECOND_DURATION_BOUNDARIES mismatch")
	}
	rustCpBounds := append(slices.Clone(rustMsBounds), parseRustF64Slice(regexp.MustCompile(`(?s)TURN_CRITICAL_PATH_DURATION_BOUNDARIES.*?bounds\.extend\(\[(.*?)\]\);`).FindStringSubmatch(clientSrc)[1])...)
	if !slices.Equal(rustCpBounds, turnCriticalPathDurationBoundaries) {
		t.Fatalf("TURN_CRITICAL_PATH_DURATION_BOUNDARIES mismatch")
	}
	rustToolRegBounds := parseRustF64Slice(regexp.MustCompile(`(?s)TOOL_REGISTRATIONS_METRIC_BUCKETS\s*:\s*&\[f64\]\s*=\s*&\[(.*?)\];`).FindStringSubmatch(namesSrc)[1])
	if !slices.Equal(rustToolRegBounds, toolRegistrationsBoundaries) {
		t.Fatalf("TOOL_REGISTRATIONS_METRIC_BUCKETS mismatch: Rust=%v Go=%v", rustToolRegBounds, toolRegistrationsBoundaries)
	}
	statsigTelemetrySrc := readRust("statsig/src/telemetry.rs")
	for _, metricName := range []string{
		`"codex.statsig.update.count"`,
		`"codex.statsig.update.duration"`,
		`"codex.statsig.snapshot.gates"`,
		`"codex.statsig.snapshot.configs"`,
	} {
		if !strings.Contains(statsigTelemetrySrc, metricName) {
			t.Fatalf("expected statsig/src/telemetry.rs to emit %s", metricName)
		}
	}

	// 3. [P0-1] & [P1-4]: Verify validation.rs rejects ',' in tag values, app-server startup suppresses cloud_config_bundle,
	// and refresh/exec drops fetch_final & load when bundle_shape contains ',' while keeping fetch_attempt & fetch.duration_ms!
	validationSrc := readRust("otel/src/metrics/validation.rs")
	if strings.Contains(validationSrc, "','") {
		t.Fatalf("unexpected comma allowance in otel/src/metrics/validation.rs")
	}
	if persona.IsValidOTelTagValue("enterprise_config,enterprise_requirements") {
		t.Fatal("persona.IsValidOTelTagValue must reject ',' strictly per validation.rs")
	}
	cloudMetricsSrc := readRust("cloud-config/src/metrics.rs")
	if !strings.Contains(cloudMetricsSrc, `sources.join(",")`) {
		t.Fatal("expected cloud-config/src/metrics.rs to join sources with ','")
	}
	bothBundleJSON := []byte(`{"config_toml":{"enterprise_managed":[{"content":"model = \"gpt-5\""}]},"requirements_toml":{"enterprise_managed":[{"content":"allowed = true"}]}}`)
	if gotShape := parseCloudConfigBundleShape(bothBundleJSON); gotShape != "enterprise_config,enterprise_requirements" {
		t.Fatalf("parseCloudConfigBundleShape = %q, want enterprise_config,enterprise_requirements", gotShape)
	}

	tuiPersona := persona.ResolvePersona("codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)", "codex-tui", "0.180.0")
	execPersona := persona.ResolvePersona("codex_exec/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color", "codex_exec", "0.180.0")

	shStartupApp := NewOtelMinuteShard(100, "node-1", 1_000_000)
	shStartupApp.RecordCloudConfigBundleMetrics(tuiPersona, "startup", 200, 42, bothBundleJSON, nil, 1_000_000)
	if !shStartupApp.IsEmpty() {
		t.Fatalf("expected codex-app-server startup cloud_config_bundle metrics to be suppressed, got counters=%d hists=%d",
			len(shStartupApp.Counters), len(shStartupApp.Histograms))
	}

	shRefresh := NewOtelMinuteShard(100, "node-1", 1_000_000)
	shRefresh.RecordCloudConfigBundleMetrics(tuiPersona, "refresh", 200, 42, bothBundleJSON, nil, 1_000_000)
	if len(shRefresh.Histograms) != 1 || shRefresh.Histograms["codex.cloud_config_bundle.fetch.duration_ms"] == nil {
		t.Fatalf("expected tagless codex.cloud_config_bundle.fetch.duration_ms histogram, got %+v", shRefresh.Histograms)
	}
	if len(shRefresh.Counters) != 1 {
		t.Fatalf("[P0-1] expected ONLY fetch_attempt to survive comma bundle_shape rejection (fetch_final & load dropped), got %+v", shRefresh.Counters)
	}
	for k, c := range shRefresh.Counters {
		if c.Name != "codex.cloud_config_bundle.fetch_attempt" {
			t.Fatalf("unexpected surviving counter %s (%+v)", k, c)
		}
	}

	// 4. [P0-2] & [P1-4]: Verify scope_with_endpoint has 0 non-test calls in codex-rs -> catalog_target == "unclassified",
	// and verify catalog_lookups.rs enum labels + ColdBootModelsPurpose!
	prodScopeWithEndpointCalls := 0
	_ = filepath.WalkDir(codexRsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".rs") {
			return walkErr
		}
		rel := filepath.ToSlash(path)
		if strings.Contains(rel, "/tests/") || strings.HasSuffix(d.Name(), "_tests.rs") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		prodPart, _, _ := strings.Cut(string(raw), "#[cfg(test)]")
		for line := range strings.SplitSeq(prodPart, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.Contains(trimmed, "scope_with_endpoint(") && !strings.HasPrefix(trimmed, "pub async fn scope_with_endpoint") {
				prodScopeWithEndpointCalls++
			}
		}
		return nil
	})
	if prodScopeWithEndpointCalls != 0 {
		t.Fatalf("expected 0 non-test calls to scope_with_endpoint in codex-rs 0.179.0, found %d", prodScopeWithEndpointCalls)
	}

	catalogSrc := readRust("otel/src/metrics/catalog_lookups.rs")
	for _, label := range []string{`"foreground"`, `"maintenance"`, `"hit"`, `"miss"`, `"error"`, `"core_memory"`, `"endpoint"`, `"fallback"`} {
		if !strings.Contains(catalogSrc, label) {
			t.Fatalf("expected catalog_lookups.rs to define enum label %s", label)
		}
	}
	if ColdBootModelsPurpose(tuiPersona) != "maintenance" || ColdBootModelsPurpose(execPersona) != "foreground" {
		t.Fatalf("unexpected ColdBootModelsPurpose: tui=%s exec=%s", ColdBootModelsPurpose(tuiPersona), ColdBootModelsPurpose(execPersona))
	}
	shModels := NewOtelMinuteShard(100, "node-1", 1_000_000)
	shModels.RecordRemoteModelsHTTPAttempt(ColdBootModelsPurpose(execPersona), 1_000_000)
	out200, src200 := classifyModelsLookupOutcome(200, nil, false)
	shModels.RecordRemoteModelsLookupOutcome("foreground", out200, src200, 1_000_000)
	if shModels.Counters["codex.remote_models.http_get_attempt|catalog_target=unclassified|purpose=foreground"] == nil {
		t.Fatalf("[P0-2] missing catalog_target=unclassified http_get_attempt counter: %+v", shModels.Counters)
	}
	if shModels.Counters["codex.remote_models.lookup.outcome|outcome=miss|purpose=foreground|source=endpoint"] == nil {
		t.Fatalf("[P1-4] missing codex.remote_models.lookup.outcome miss/endpoint counter: %+v", shModels.Counters)
	}

	// 5. Analytics 84-key CodexTurnEventParams & all 10 event structs parity.
	rustStructs := parseRustSourceStructs(readRust("analytics/src/turn_critical_path.rs"))
	maps.Copy(rustStructs, parseRustSourceStructs(readRust("analytics/src/events.rs")))
	reqTurnKeys, allTurnKeys := expandRustStructFields(rustStructs, "CodexTurnEventParams")
	if len(allTurnKeys) != 84 || len(reqTurnKeys) != 81 {
		t.Fatalf("expected 84 total / 81 required CodexTurnEventParams keys, got %d / %d", len(allTurnKeys), len(reqTurnKeys))
	}

	initBytes, err := BuildThreadInitializedPayloadWithMode(
		tuiPersona, "01970000-0000-7000-8000-000000000010", "01970000-0000-7000-8000-000000000010",
		"gpt-5.3-codex", "user", "", "", "new", "", false, 1767225600,
	)
	if err != nil {
		t.Fatalf("BuildThreadInitializedPayloadWithMode: %v", err)
	}
	initParams := gjson.GetBytes(initBytes, "events.0.event_params")
	assertJSONKeysMatchRustStruct(t, "codex_thread_initialized", rustStructs, "ThreadInitializedEventParams", initParams)
	assertJSONKeysMatchRustStruct(t, "app_server_client", rustStructs, "CodexAppServerClientMetadata", initParams.Get("app_server_client"))
	assertJSONKeysMatchRustStruct(t, "runtime", rustStructs, "CodexRuntimeMetadata", initParams.Get("runtime"))

	ttft, dur := int64(120), int64(1500)
	searchAction := "search"
	oneQuery := uint64(1)
	turnBytes, err := BuildTurnEventsPayload(
		TurnAnalyticsInput{
			Persona: tuiPersona, ThreadID: "01970000-0000-7000-8000-000000000010",
			SessionID: "01970000-0000-7000-8000-000000000010", TurnID: "01970000-0000-7000-8000-000000000020",
			RootTurnID: "01970000-0000-7000-8000-000000000020", Model: "gpt-5.3-codex",
			Effort: "high", IsFirstTurn: true, StartedAtMs: 1767225608_900, CompletedAtMs: 1767225610_400,
			ToolRecords: []simstate.PendingToolRecord{
				{CallID: "c_dyn", ToolName: "my_tool", Kind: "dynamic", OriginatingResponseID: "r1", SubsequentResponseID: "r2", Resolved: true, Success: true, TotalItems: 1, TextItems: 1},
				{CallID: "c_ctrl", ToolName: "update_plan", Kind: "control", OriginatingResponseID: "r1", Resolved: true, Success: true},
				{CallID: "c_cmd", ToolName: "shell", Kind: "shell", OriginatingResponseID: "r1", Resolved: true, Success: true},
				{CallID: "c_fc", ToolName: "apply_patch", Kind: "file_change", OriginatingResponseID: "r1", Resolved: true, Success: true},
				{CallID: "c_mcp", ToolName: "search_docs", Kind: "mcp", ServerName: "codex_apps", OriginatingResponseID: "r1", Resolved: true, Success: true},
				{CallID: "c_col", ToolName: "spawn_agent", Kind: "collab", OriginatingResponseID: "r1", Resolved: true, Success: true},
			},
			WebSearchCalls: []simstate.ObservedWebSearchCall{{ID: "ws_1", Action: &searchAction, QueryCount: &oneQuery, OriginatingResponseID: "r1", SubsequentResponseID: "r2"}},
			ImageGenCalls:  []simstate.ObservedImageGenCall{{CallID: "ig_1", Status: "completed", RevisedPromptPresent: true, OriginatingResponseID: "r1", SubsequentResponseID: "r2"}},
		},
		BridgeWireObservation{
			Kind: ObsKindTurnDone, Transport: "ws", Status: 101, ResponseID: "r2",
			CompletedStatus: "completed",
			ObsTimingWire:   ObsTimingWire{TTFTMs: &ttft, DurationMs: &dur},
			ObsPayloadWire: ObsPayloadWire{
				CompactionCompleted: true,
				Tools: &simstate.ToolsObservation{
					Total: 8, DynamicTool: 1, ShellCommand: 1, FileChange: 1, MCPTool: 1, SubagentTool: 1,
					WebSearch: 1, ImageGeneration: 1, WebSearchQueryPresent: true, ImageRevisedPromptPresent: true,
				},
			},
		},
	)
	if err != nil {
		t.Fatalf("BuildTurnEventsPayload: %v", err)
	}
	evTypeToRustStruct := map[string]string{
		EventTurn: "CodexTurnEventParams", EventDynamicToolCall: "CodexDynamicToolCallEventParams",
		EventControlToolCall: "CodexControlToolCallEventParams", EventCommandExecution: "CodexCommandExecutionEventParams",
		EventFileChange: "CodexFileChangeEventParams", EventMCPToolCall: "CodexMcpToolCallEventParams",
		EventCollabAgentToolCall: "CodexCollabAgentToolCallEventParams", EventWebSearch: "CodexWebSearchEventParams",
		EventImageGeneration: "CodexImageGenerationEventParams", EventCompaction: "CodexCompactionEventParams",
	}
	seenEventTypes := make(map[string]bool)
	emittedEvents := gjson.GetBytes(turnBytes, "events").Array()
	if len(emittedEvents) == 0 || emittedEvents[len(emittedEvents)-1].Get("event_type").Str != EventTurn {
		t.Fatalf("expected codex_turn_event to be strictly last in events[], got %s", string(turnBytes))
	}
	for _, ev := range emittedEvents {
		evType := ev.Get("event_type").Str
		if evType == EventDynamicToolCall {
			t.Fatalf("BuildTurnEventsPayload must suppress codex_dynamic_tool_call_event: %s", ev.Raw)
		}
		rustName, ok := evTypeToRustStruct[evType]
		if !ok {
			t.Fatalf("unexpected analytics event_type %q", evType)
		}
		seenEventTypes[evType] = true
		assertJSONKeysMatchRustStruct(t, evType, rustStructs, rustName, ev.Get("event_params"))
	}
	if len(seenEventTypes) != len(evTypeToRustStruct)-1 {
		t.Fatalf("verified %d reportable event types, want %d (seen=%v)", len(seenEventTypes), len(evTypeToRustStruct)-1, seenEventTypes)
	}
	dynEnv := buildDynamicToolCallEvent(CodexToolItemEventBase{
		ThreadID: "01970000-0000-7000-8000-000000000010", SessionID: "01970000-0000-7000-8000-000000000010",
		TurnID: "01970000-0000-7000-8000-000000000020", ItemID: "c_dyn",
		AppServerClient: buildAppServerClientMeta(tuiPersona, false), Runtime: buildRuntimeMeta(tuiPersona),
		ToolName: "my_tool", FinalApprovalOutcome: "unknown", TerminalStatus: "completed",
	}, simstate.PendingToolRecord{CallID: "c_dyn", ToolName: "my_tool", Resolved: true, Success: true, TotalItems: 1, TextItems: 1})
	dynBytes, err := json.Marshal(dynEnv)
	if err != nil {
		t.Fatalf("json.Marshal(dynEnv): %v", err)
	}
	assertJSONKeysMatchRustStruct(t, EventDynamicToolCall, rustStructs, "CodexDynamicToolCallEventParams", gjson.GetBytes(dynBytes, "event_params"))
}
