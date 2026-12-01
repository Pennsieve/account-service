package dockerhub

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
)

const (
	testMaxParam  = "/test/account-service/provisioner-max-release"
	testImage     = "pennsieve/img"
	testLatestKey = "/test/account-service/provisioner-latest-tag/pennsieve/img"
)

// erroringSSM fails reads of one parameter while failName is set.
type erroringSSM struct {
	*fakeSSM
	failName string
}

func (f *erroringSSM) GetParameter(ctx context.Context, in *ssm.GetParameterInput, optFns ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	if f.failName != "" && *in.Name == f.failName {
		f.getCalls++
		return nil, errors.New("throttled")
	}
	return f.fakeSSM.GetParameter(ctx, in, optFns...)
}

// newCeilingResolver builds a Docker Hub resolver whose shared cache says
// absolute is the newest release and whose registry lists tags.
func newCeilingResolver(absolute string, tags []string) (*Resolver, *erroringSSM, *fakeHTTP) {
	s := &erroringSSM{fakeSSM: newFakeSSM()}
	if absolute != "" {
		s.params[testLatestKey] = absolute
	}
	h := &fakeHTTP{tags: tags}
	r := newTestResolver(&fakeSecrets{value: `{"username":"u","password":"p"}`}, s, h)
	r.maxReleaseParam = testMaxParam
	return r, s, h
}

func TestParseMaxRelease(t *testing.T) {
	cases := map[string]string{
		"v1.2.3":   "v1.2.3",
		" v1.2.3 ": "v1.2.3",
		"none":     "",
		"":         "",
		"v1.2":     "",
		"latest":   "",
		"v1.2.3-x": "",
	}
	for in, want := range cases {
		if got := ParseMaxRelease(in); got != want {
			t.Errorf("ParseMaxRelease(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHighestSemverAtMost(t *testing.T) {
	tags := []string{"v1.8.9", "v1.8.12", "v1.9.0", "v1.10.0", "latest", "v1.9.1-rc1"}
	cases := []struct{ ceiling, want string }{
		{"", "v1.10.0"},
		{"v2.0.0", "v1.10.0"},
		{"v1.10.0", "v1.10.0"},
		{"v1.9.5", "v1.9.0"},
		{"v1.8.10", "v1.8.9"},
		{"v1.0.0", ""},
	}
	for _, c := range cases {
		if got := highestSemverAtMost(tags, c.ceiling); got != c.want {
			t.Errorf("highestSemverAtMost(ceiling %q) = %q, want %q", c.ceiling, got, c.want)
		}
	}
}

func TestLatestVersion_Ceiling(t *testing.T) {
	tags := []string{"v1.8.12", "v1.9.0", "v1.9.3", "v1.10.0", "latest"}
	cases := []struct {
		name      string
		param     string // "" = parameter missing
		want      string
		wantLists int // registry tag listings
	}{
		{"no parameter", "", "v1.10.0", 0},
		{"none", "none", "v1.10.0", 0},
		{"malformed", "v1.9", "v1.10.0", 0},
		{"ceiling above newest", "v2.0.0", "v1.10.0", 0},
		{"ceiling at newest", "v1.10.0", "v1.10.0", 0},
		{"ceiling below newest, exact release", "v1.9.3", "v1.9.3", 1},
		{"ceiling between releases", "v1.9.9", "v1.9.3", 1},
		{"ceiling below every release", "v1.0.0", "", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, s, h := newCeilingResolver("v1.10.0", tags)
			if c.param != "" {
				s.params[testMaxParam] = c.param
			}
			if got := r.LatestVersion(context.Background(), testImage); got != c.want {
				t.Errorf("LatestVersion = %q, want %q", got, c.want)
			}
			if h.tagCalls != c.wantLists {
				t.Errorf("tag listings = %d, want %d", h.tagCalls, c.wantLists)
			}
			// The shared cache keeps the absolute newest release.
			if s.params[testLatestKey] != "v1.10.0" || s.putCalls != 0 {
				t.Errorf("shared latest-tag cache changed: %q (%d puts)", s.params[testLatestKey], s.putCalls)
			}
		})
	}
}

func TestLatestVersion_CeilingCachedAndListingFailure(t *testing.T) {
	r, s, h := newCeilingResolver("v1.10.0", []string{"v1.9.0", "v1.10.0"})
	s.params[testMaxParam] = "v1.9.5"
	ctx := context.Background()

	if got := r.LatestVersion(ctx, testImage); got != "v1.9.0" {
		t.Fatalf("LatestVersion = %q, want v1.9.0", got)
	}
	// Within the TTLs: no new registry or ceiling reads.
	reads := s.getCalls
	if got := r.LatestVersion(ctx, testImage); got != "v1.9.0" || h.tagCalls != 1 || s.getCalls != reads {
		t.Errorf("cached: got %q, %d listings, %d new SSM reads", got, h.tagCalls, s.getCalls-reads)
	}

	// Expire everything; listing fails → stale capped value for the same ceiling.
	r.now = func() time.Time { return time.Now().Add(time.Hour) }
	h.failTags = true
	if got := r.LatestVersion(ctx, testImage); got != "v1.9.0" {
		t.Errorf("stale capped value = %q, want v1.9.0", got)
	}

	// A different ceiling with listing still failing → unknown, never above it.
	s.params[testMaxParam] = "v1.9.8"
	r.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if got := r.LatestVersion(ctx, testImage); got != "" {
		t.Errorf("new ceiling without listing = %q, want \"\"", got)
	}
}

func TestMaxRelease_ReadErrors(t *testing.T) {
	ctx := context.Background()
	clock := time.Now()

	// Never read successfully → no ceiling.
	r, s, _ := newCeilingResolver("v1.10.0", nil)
	r.now = func() time.Time { return clock }
	s.failName = testMaxParam
	if got := r.MaxRelease(ctx); got != "" {
		t.Errorf("cold read error = %q, want no ceiling", got)
	}

	// Read once, then errors → keep the last value (fail closed).
	r, s, _ = newCeilingResolver("v1.10.0", nil)
	r.now = func() time.Time { return clock }
	s.params[testMaxParam] = "v1.9.0"
	if got := r.MaxRelease(ctx); got != "v1.9.0" {
		t.Fatalf("MaxRelease = %q, want v1.9.0", got)
	}
	s.failName = testMaxParam
	clock = clock.Add(2 * time.Minute)
	if got := r.MaxRelease(ctx); got != "v1.9.0" {
		t.Errorf("read error after success = %q, want last value v1.9.0", got)
	}
	// The failed read is retried only after the TTL.
	calls := s.getCalls
	r.MaxRelease(ctx)
	if s.getCalls != calls {
		t.Errorf("read error retried within TTL")
	}

	// Lifted to none → no ceiling after the TTL.
	s.failName = ""
	s.params[testMaxParam] = "none"
	clock = clock.Add(2 * time.Minute)
	if got := r.MaxRelease(ctx); got != "" {
		t.Errorf("after lifting = %q, want no ceiling", got)
	}
}

func TestMaxRelease_DisabledWithoutParam(t *testing.T) {
	r, s, _ := newCeilingResolver("v1.10.0", nil)
	r.maxReleaseParam = ""
	s.params[testMaxParam] = "v1.0.0"
	if got := r.MaxRelease(context.Background()); got != "" || s.getCalls != 0 {
		t.Errorf("MaxRelease without param = %q (%d SSM reads)", got, s.getCalls)
	}
}

func TestNewResolverFromEnv_MaxReleaseParam(t *testing.T) {
	t.Setenv("PROVISIONER_IMAGE_REGISTRY", "")
	t.Setenv("PROVISIONER_MAX_RELEASE_PARAM", testMaxParam)
	if r := NewResolverFromEnv(awsTestConfig()); r.maxReleaseParam != testMaxParam {
		t.Errorf("maxReleaseParam = %q", r.maxReleaseParam)
	}
}

func awsTestConfig() aws.Config { return aws.Config{Region: "us-east-1"} }
