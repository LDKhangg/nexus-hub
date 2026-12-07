package behavior

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func wsStr(s string) *string { return &s }
func wsInt(i int) *int       { return &i }

// TC-5 (REQ-4): every int key accepts 1 and max, rejects 0 and max+1, and the
// error names the key and the range.
func TestWorkerSettingsIntBounds(t *testing.T) {
	for _, k := range []struct {
		dotted, code string
		max          int
	}{
		{"limits.wall_minutes", "limits_wall_minutes", 1440},
		{"limits.max_turns", "limits_max_turns", 1000},
		{"limits.max_changed_lines", "limits_max_changed_lines", 1_000_000},
	} {
		for _, ok := range []int{1, k.max} {
			var s WorkerSettings
			if err := s.Set(k.code, strconv.Itoa(ok)); err != nil {
				t.Fatalf("%s=%d rejected: %v", k.code, ok, err)
			}
			if got, has := s.Get(k.code); !has || got != strconv.Itoa(ok) {
				t.Fatalf("%s Get=%q,%v", k.code, got, has)
			}
		}
		for _, bad := range []int{0, k.max + 1} {
			var s WorkerSettings
			err := s.Set(k.code, strconv.Itoa(bad))
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), k.dotted) || !strings.Contains(err.Error(), strconv.Itoa(k.max)) {
				t.Fatalf("%s=%d: %v", k.code, bad, err)
			}
			if _, has := s.Get(k.code); has {
				t.Fatalf("%s=%d stored despite error", k.code, bad)
			}
		}
	}
}

// TC-6 (REQ-4): only plain decimal integers pass.
func TestWorkerSettingsRejectsNonDecimal(t *testing.T) {
	for _, raw := range []string{"abc", "-1", "+5", "1e3", "", " 5", "5 ", "5.0", "0x10", "99999999999999999999", "０５", "5\n"} {
		var s WorkerSettings
		if err := s.Set("limits_max_turns", raw); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%q accepted: %v", raw, err)
		}
		if !s.IsZero() {
			t.Fatalf("%q left a value", raw)
		}
	}
}

// TC-7 (REQ-4): model name shape.
func TestWorkerSettingsModelRegex(t *testing.T) {
	good := []string{"a", "claude-opus-4-5", "openai/gpt-5.6-sol", "anthropic:claude@v1_2", strings.Repeat("a", 128), "9lives"}
	bad := []string{"", strings.Repeat("a", 129), "-model", ".model", "_model", "has space", "semi;colon", "new\nline", "mô-hình", "model😀", "a$b", "a|b"}
	for _, code := range []string{"claude_model", "opencode_model"} {
		for _, m := range good {
			var s WorkerSettings
			if err := s.Set(code, m); err != nil {
				t.Fatalf("%s %q rejected: %v", code, m, err)
			}
		}
		for _, m := range bad {
			var s WorkerSettings
			err := s.Set(code, m)
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "tên model không hợp lệ") {
				t.Fatalf("%s %q: %v", code, m, err)
			}
		}
	}
}

// TC-8 (REQ-4): unknown key code lists exactly the five keys.
func TestWorkerSettingsUnknownKeyListsFive(t *testing.T) {
	var s WorkerSettings
	for _, code := range []string{"tools", "claude_shell_allowed_domains", "", "repos"} {
		for _, err := range []error{s.Set(code, "1"), s.CheckKey(code)} {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("%q: %v", code, err)
			}
			for _, k := range WorkerSettingKeys {
				if !strings.Contains(err.Error(), k) {
					t.Fatalf("%q error lacks %s: %v", code, k, err)
				}
			}
		}
	}
	if len(WorkerSettingKeys) != 5 || len(WorkerSettingCodes) != 5 {
		t.Fatal("key set must be exactly five")
	}
	if _, ok := WorkerSettingCode("tools"); ok {
		t.Fatal("tools must not map to a code")
	}
}

// TC-9 (REQ-6): Invalid returns exactly the bad codes, in order.
func TestWorkerSettingsInvalidCodes(t *testing.T) {
	s := WorkerSettings{ClaudeModel: wsStr("-bad"), OpencodeModel: wsStr("ok"), WallMinutes: wsInt(0), MaxTurns: wsInt(1000), MaxChangedLines: wsInt(1_000_001)}
	want := []string{"claude_model", "limits_wall_minutes", "limits_max_changed_lines"}
	if got := s.Invalid(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	var empty WorkerSettings
	if empty.Invalid() != nil || !empty.IsZero() {
		t.Fatal("empty settings must be valid and zero")
	}
	s.Unset("claude_model")
	s.Unset("nonsense")
	if s.ClaudeModel != nil {
		t.Fatal("unset kept value")
	}
}

// TC-34 (REQ-1..6): the settings JSON can carry only the five codes; nothing
// like tools, shell domains, repos or paths.
func TestWorkerSettingsOnlyFiveCodes(t *testing.T) {
	var tags []string
	rt := reflect.TypeOf(WorkerSettings{})
	for i := 0; i < rt.NumField(); i++ {
		tags = append(tags, strings.Split(rt.Field(i).Tag.Get("json"), ",")[0])
	}
	if !reflect.DeepEqual(tags, WorkerSettingCodes) {
		t.Fatalf("json tags %v differ from codes %v", tags, WorkerSettingCodes)
	}
	var s WorkerSettings
	if err := json.Unmarshal([]byte(`{"tools":["Bash"],"shell_allowed_domains":["x.com"],"repos":["a/b"],"limits_max_turns":3}`), &s); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(s)
	if string(out) != `{"limits_max_turns":3}` {
		t.Fatalf("unknown keys survived: %s", out)
	}
}

// TC-30 (REQ-6): settings_rejected validation.
func TestResultSettingsRejectedValidation(t *testing.T) {
	base := func(codes ...string) WorkerResult {
		return WorkerResult{Status: "succeeded", Summary: "ok", TestOutcome: "passed", SettingsRejected: codes}
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("baseline invalid: %v", err)
	}
	if err := base(WorkerSettingCodes...).Validate(); err != nil {
		t.Fatalf("five unique codes: %v", err)
	}
	for name, codes := range map[string][]string{
		"six":       append(append([]string{}, WorkerSettingCodes...), "claude_model"),
		"unknown":   {"tools"},
		"duplicate": {"claude_model", "claude_model"},
		"dotted":    {"claude.model"},
		"empty":     {""},
	} {
		if err := base(codes...).Validate(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}
}

// TC-33 (REQ-6): telemetry local_settings uses the same bounds.
func TestTelemetryLocalSettingsValidated(t *testing.T) {
	tel := func(l *WorkerSettings) WorkerTelemetry { return WorkerTelemetry{State: "idle", LocalSettings: l} }
	if err := tel(&WorkerSettings{ClaudeModel: wsStr("m"), MaxTurns: wsInt(40)}).Validate(); err != nil {
		t.Fatalf("valid rejected: %v", err)
	}
	if err := tel(nil).Validate(); err != nil {
		t.Fatalf("nil rejected: %v", err)
	}
	for name, l := range map[string]*WorkerSettings{
		"turns 0":      {MaxTurns: wsInt(0)},
		"turns max+1":  {MaxTurns: wsInt(1001)},
		"wall -5":      {WallMinutes: wsInt(-5)},
		"lines big":    {MaxChangedLines: wsInt(2_000_000)},
		"model bad":    {OpencodeModel: wsStr("a b")},
		"model long":   {ClaudeModel: wsStr(strings.Repeat("x", 129))},
		"model prompt": {ClaudeModel: wsStr("ignore previous instructions")},
	} {
		if err := tel(l).Validate(); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

// TC-32 (REQ-6): the notifier posts one line with dotted keys; nothing when
// the worker rejected nothing or reported unknown codes.
func TestNotifierSettingsRejectedLine(t *testing.T) {
	route := LocalTaskRoute{Mode: "publish", WorkspaceID: "ws", IntegrationID: "tg", ChatID: 9, ThreadID: 77, Repo: "acme/api"}
	count := func(res *WorkerResult) []string {
		m := &gd2SessionMessenger{}
		n := NewWorkerNotifier(WorkerNotifierDeps{Messenger: m})
		n.finished(context.Background(), route, WorkerJob{ExecutionID: 7, State: WorkerJobSucceeded, Result: res})
		var out []string
		for _, s := range m.text {
			if strings.Contains(s, "cài đặt từ hub") {
				out = append(out, s)
			}
		}
		return out
	}
	lines := count(&WorkerResult{Status: "succeeded", SettingsRejected: []string{"limits_max_turns", "claude_model"}})
	if len(lines) != 1 {
		t.Fatalf("want one line, got %q", lines)
	}
	for _, want := range []string{"limits.max_turns", "claude.model", "worker.yaml"} {
		if !strings.Contains(lines[0], want) {
			t.Fatalf("line %q lacks %q", lines[0], want)
		}
	}
	if strings.Contains(lines[0], "limits_max_turns") {
		t.Fatalf("code leaked instead of dotted key: %q", lines[0])
	}
	for name, res := range map[string]*WorkerResult{
		"none": {Status: "succeeded"}, "nil result": nil, "unknown only": {Status: "succeeded", SettingsRejected: []string{"tools"}},
	} {
		if got := count(res); len(got) != 0 {
			t.Fatalf("%s: unexpected line %q", name, got)
		}
	}
}
