package behavior

import (
	"context"
	"errors"
	"strings"
)

const (
	msgWorkerNoDevices   = "Chưa có máy local nào. Dùng /worker enroll để ghép nối."
	msgWorkerOldFeatures = "Máy chưa cập nhật, cài đặt từ hub chưa có tác dụng."
)

// settingsErrorText turns a settings error into the owner reply. ok is false
// when the error is not one the owner can act on.
func settingsErrorText(err error, device string) (string, bool) {
	switch {
	case errors.Is(err, ErrWorkerDeviceNotFound):
		return "Không có máy " + device + ".", true
	case errors.Is(err, ErrInvalid):
		return strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "), true
	}
	return "", false
}

// workerSetCommand handles /worker set and /worker unset. value nil unsets.
func (w *InboxWorker) workerSetCommand(ctx context.Context, workspaceID, device, key string, value *string, actor string) (string, error) {
	code, ok := WorkerSettingCode(key)
	if !ok {
		return strings.TrimPrefix(errUnknownSettingKey().Error(), ErrInvalid.Error()+": "), nil
	}
	old, err := w.d.WorkerSettings.SetDeviceSetting(ctx, workspaceID, device, code, value, actor)
	if err != nil {
		if text, ok := settingsErrorText(err, device); ok {
			return text, nil
		}
		return "", err
	}
	if value == nil {
		return key + ": bỏ cài đặt hub, dùng worker.yaml.", nil
	}
	if old != nil && *old == *value {
		return key + " đã là " + *value + ".", nil
	}
	prev := "chưa đặt"
	if old != nil {
		prev = *old
	}
	return key + ": " + prev + " → " + *value + ". Áp dụng từ job tiếp theo.", nil
}

// workerConfigCommand handles /worker config [máy].
func (w *InboxWorker) workerConfigCommand(ctx context.Context, workspaceID, device string) (string, error) {
	var records []WorkerTelemetryRecord
	if w.d.WorkerTelemetry != nil {
		if r, err := w.d.WorkerTelemetry.ListTelemetry(ctx, workspaceID); err == nil {
			records = r
		}
	}
	if device != "" {
		dev, st, err := w.d.WorkerSettings.DeviceSettings(ctx, workspaceID, device)
		if err != nil {
			if text, ok := settingsErrorText(err, device); ok {
				return text, nil
			}
			return "", err
		}
		return formatWorkerConfig(dev, st, records), nil
	}
	devices, err := w.d.Workers.ListDevices(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	var blocks []string
	for _, d := range devices {
		if d.RevokedAt != nil {
			continue
		}
		_, st, err := w.d.WorkerSettings.DeviceSettings(ctx, workspaceID, d.Name)
		if err != nil {
			if errors.Is(err, ErrWorkerDeviceNotFound) {
				continue
			}
			return "", err
		}
		blocks = append(blocks, formatWorkerConfig(d, st, records))
	}
	if len(blocks) == 0 {
		return msgWorkerNoDevices, nil
	}
	return strings.Join(blocks, "\n\n"), nil
}

func formatWorkerConfig(dev WorkerDevice, hub WorkerSettings, records []WorkerTelemetryRecord) string {
	var local WorkerSettings
	executor := ""
	for _, r := range records {
		if r.DeviceID != dev.ID {
			continue
		}
		executor = r.Snapshot.Executor
		if r.Snapshot.LocalSettings != nil {
			local = *r.Snapshot.LocalSettings
		}
		break
	}
	lines := []string{"🖥 " + dev.Name}
	for i, key := range WorkerSettingKeys {
		code := WorkerSettingCodes[i]
		var line string
		if v, ok := hub.Get(code); ok {
			line = key + ": " + v + " (hub)"
		} else if v, ok := local.Get(code); ok {
			line = key + ": " + v + " (máy)"
		} else {
			line = key + ": theo worker.yaml"
		}
		if (code == "claude_model" && executor == "opencode") || (code == "opencode_model" && executor == "claude") {
			line += " · không dùng"
		}
		lines = append(lines, line)
	}
	supported := false
	for _, f := range dev.Features {
		if f == FeatureSettings {
			supported = true
		}
	}
	if !supported {
		lines = append(lines, msgWorkerOldFeatures)
	}
	return strings.Join(lines, "\n")
}
