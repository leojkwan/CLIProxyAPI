package config

import "testing"

func TestErrorLogsOmitRequestContentSetting(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml string
		want bool
	}{
		"default":        {"port: 8317\n", false},
		"flat":           {"error-logs-omit-request-content: true\n", true},
		"config version": {"config-version: 8\nobservability:\n  logs:\n    error-logs-omit-request-content: true\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := ParseConfigBytes([]byte(tc.yaml))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.ErrorLogsOmitRequestContent != tc.want {
				t.Fatalf("setting = %t, want %t", cfg.ErrorLogsOmitRequestContent, tc.want)
			}
		})
	}
}
