package compute

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

type fakeGate struct {
	ceiling string
	latest  string // capped latest LatestVersion reports
}

func (f fakeGate) MaxRelease(context.Context) string            { return f.ceiling }
func (f fakeGate) LatestVersion(context.Context, string) string { return f.latest }

func TestGateProvisionerTag(t *testing.T) {
	cases := []struct {
		name       string
		gate       fakeGate
		tag        string
		want       string
		wantStatus int // 0 = allowed
	}{
		{"no ceiling keeps release", fakeGate{"", "v1.10.0"}, "v1.11.0", "v1.11.0", 0},
		{"no ceiling keeps latest", fakeGate{"", "v1.10.0"}, "latest", "latest", 0},
		{"below ceiling", fakeGate{"v1.9.0", "v1.9.0"}, "v1.8.12", "v1.8.12", 0},
		{"at ceiling", fakeGate{"v1.9.0", "v1.9.0"}, "v1.9.0", "v1.9.0", 0},
		{"above ceiling refused", fakeGate{"v1.9.0", "v1.9.0"}, "v1.10.0", "", http.StatusBadRequest},
		{"above ceiling without v refused", fakeGate{"v1.9.0", "v1.9.0"}, "1.9.1", "", http.StatusBadRequest},
		{"latest resolves to capped", fakeGate{"v1.9.5", "v1.9.0"}, "latest", "v1.9.0", 0},
		{"other floating tag resolves to capped", fakeGate{"v1.9.5", "v1.9.0"}, "dev", "v1.9.0", 0},
		{"no release under ceiling", fakeGate{"v1.0.0", ""}, "latest", "", http.StatusServiceUnavailable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := gateProvisionerTag(context.Background(), c.gate, "", c.tag)
			if c.wantStatus == 0 {
				if err != nil || got != c.want {
					t.Errorf("gateProvisionerTag(%q) = %q, %v; want %q", c.tag, got, err, c.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("gateProvisionerTag(%q) = %q, want an error", c.tag, got)
			}
			resp := provisionerTagErrorResponse("TestHandler", err)
			if resp.StatusCode != c.wantStatus {
				t.Errorf("status = %d, want %d", resp.StatusCode, c.wantStatus)
			}
			var body struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal([]byte(resp.Body), &body); err != nil {
				t.Fatalf("body %q: %v", resp.Body, err)
			}
			if !strings.Contains(body.Message, c.gate.ceiling) {
				t.Errorf("message %q does not name the ceiling %s", body.Message, c.gate.ceiling)
			}
		})
	}
}
