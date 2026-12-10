package behavior

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// FeatureSettings is the poll feature a worker sends when it applies the
// settings carried in a lease.
const FeatureSettings = "settings.v1"

// Bounds shared by the hub check, the worker settings check and worker.yaml.
const (
	WorkerMaxWallMinutes  = 1440
	WorkerMaxTurns        = 1000
	WorkerMaxChangedLines = 1_000_000
)

// WorkerModelRE is the allowed shape of a model name.
var WorkerModelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`)

// WorkerSettings are the hub-settable worker options. A nil field is unset.
// JSON names are the key codes.
type WorkerSettings struct {
	ClaudeModel     *string `json:"claude_model,omitempty"`
	OpencodeModel   *string `json:"opencode_model,omitempty"`
	WallMinutes     *int    `json:"limits_wall_minutes,omitempty"`
	MaxTurns        *int    `json:"limits_max_turns,omitempty"`
	MaxChangedLines *int    `json:"limits_max_changed_lines,omitempty"`
}

// WorkerSettingKeys are the dotted key names the owner may set.
var WorkerSettingKeys = []string{
	"claude.model", "opencode.model", "limits.wall_minutes", "limits.max_turns", "limits.max_changed_lines",
}

// WorkerSettingCodes are the key codes in WorkerSettingKeys order.
var WorkerSettingCodes = []string{
	"claude_model", "opencode_model", "limits_wall_minutes", "limits_max_turns", "limits_max_changed_lines",
}

// WorkerSettingCode maps a dotted key to its code.
func WorkerSettingCode(dotted string) (string, bool) {
	for i, k := range WorkerSettingKeys {
		if k == dotted {
			return WorkerSettingCodes[i], true
		}
	}
	return "", false
}

// WorkerSettingDotted maps a code to its dotted key.
func WorkerSettingDotted(code string) (string, bool) {
	for i, c := range WorkerSettingCodes {
		if c == code {
			return WorkerSettingKeys[i], true
		}
	}
	return "", false
}

func errUnknownSettingKey() error {
	return fmt.Errorf("%w: khóa không hợp lệ, chỉ dùng: %s", ErrInvalid, strings.Join(WorkerSettingKeys, ", "))
}

func errSettingRange(dotted string, max int) error {
	return fmt.Errorf("%w: %s phải từ 1 đến %d", ErrInvalid, dotted, max)
}

var errSettingModel = fmt.Errorf("%w: tên model không hợp lệ", ErrInvalid)

func (s *WorkerSettings) intField(code string) (**int, string, int, bool) {
	switch code {
	case "limits_wall_minutes":
		return &s.WallMinutes, "limits.wall_minutes", WorkerMaxWallMinutes, true
	case "limits_max_turns":
		return &s.MaxTurns, "limits.max_turns", WorkerMaxTurns, true
	case "limits_max_changed_lines":
		return &s.MaxChangedLines, "limits.max_changed_lines", WorkerMaxChangedLines, true
	}
	return nil, "", 0, false
}

func (s *WorkerSettings) modelField(code string) (**string, bool) {
	switch code {
	case "claude_model":
		return &s.ClaudeModel, true
	case "opencode_model":
		return &s.OpencodeModel, true
	}
	return nil, false
}

// Set parses raw for the key code and stores it. Ints are plain decimal.
func (s *WorkerSettings) Set(code, raw string) error {
	if f, ok := s.modelField(code); ok {
		if !WorkerModelRE.MatchString(raw) {
			return errSettingModel
		}
		v := raw
		*f = &v
		return nil
	}
	f, dotted, max, ok := s.intField(code)
	if !ok {
		return errUnknownSettingKey()
	}
	n, err := strconv.Atoi(raw)
	if err != nil || strings.HasPrefix(raw, "+") || n < 1 || n > max {
		return errSettingRange(dotted, max)
	}
	*f = &n
	return nil
}

// Unset clears one key; an unknown code is ignored.
func (s *WorkerSettings) Unset(code string) {
	if f, ok := s.modelField(code); ok {
		*f = nil
	} else if f, _, _, ok := s.intField(code); ok {
		*f = nil
	}
}

// Get returns the value as the owner would type it.
func (s *WorkerSettings) Get(code string) (string, bool) {
	if f, ok := s.modelField(code); ok {
		if *f == nil {
			return "", false
		}
		return **f, true
	}
	if f, _, _, ok := s.intField(code); ok {
		if *f == nil {
			return "", false
		}
		return strconv.Itoa(**f), true
	}
	return "", false
}

// CheckKey checks the value held for one key code; an unset key passes.
func (s *WorkerSettings) CheckKey(code string) error {
	if f, ok := s.modelField(code); ok {
		if *f != nil && !WorkerModelRE.MatchString(**f) {
			return errSettingModel
		}
		return nil
	}
	if f, dotted, max, ok := s.intField(code); ok {
		if *f != nil && (**f < 1 || **f > max) {
			return errSettingRange(dotted, max)
		}
		return nil
	}
	return errUnknownSettingKey()
}

// Invalid returns the codes whose held value fails the check.
func (s *WorkerSettings) Invalid() []string {
	var out []string
	for _, code := range WorkerSettingCodes {
		if s.CheckKey(code) != nil {
			out = append(out, code)
		}
	}
	return out
}

// IsZero reports whether no key is set.
func (s WorkerSettings) IsZero() bool {
	return s.ClaudeModel == nil && s.OpencodeModel == nil && s.WallMinutes == nil && s.MaxTurns == nil && s.MaxChangedLines == nil
}

// ErrWorkerDeviceNotFound is returned when no active device has the name.
var ErrWorkerDeviceNotFound = fmt.Errorf("%w: device", ErrNotFound)

// WorkerSettingsStore reads and changes hub-set settings per active device.
type WorkerSettingsStore interface {
	// DeviceSettings resolves the active device by name; ErrNotFound when none.
	DeviceSettings(ctx context.Context, ws, deviceName string) (WorkerDevice, WorkerSettings, error)
	// SetDeviceSetting sets (value != nil) or unsets one key in one
	// transaction and audits a change. It returns the old value.
	SetDeviceSetting(ctx context.Context, ws, deviceName, code string, value *string, actor string) (old *string, err error)
}
