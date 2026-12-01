package dockerhub

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// Maximum provisioner release (change control).
//
// The SSM String parameter named by PROVISIONER_MAX_RELEASE_PARAM
// (/<env>/account-service/provisioner-max-release) holds either a release tag
// vX.Y.Z, which becomes the ceiling, or anything else ("none", the Terraform
// default), which means no ceiling. With a ceiling, LatestVersion reports the
// highest release at or below it, so new and updated nodes default to that
// release and nodes at it are not offered an update.
//
// The ceiling is applied when versions are read, not when the shared
// latest-tag cache is written: that cache keeps holding the absolute newest
// release, and the scheduled refresher needs no access to the ceiling.
//
// Failure mode: the value is cached in-process for maxReleaseTTL. A missing
// parameter means no ceiling. Any other read error keeps the last value this
// container read (fail closed: a ceiling in force stays in force through an SSM
// outage), and only when the container never read the parameter does it fall
// back to no ceiling, so an SSM error never blocks node operations. Either way
// the error is logged and the read is retried after maxReleaseTTL.

// defaultMaxReleaseTTL bounds how long a warm container reuses the ceiling, so
// the list endpoint does not read SSM on every request while an operator's
// change still takes effect within about a minute.
const defaultMaxReleaseTTL = time.Minute

type maxReleaseState struct {
	value     string // "" = no ceiling
	known     bool   // the parameter has been read successfully at least once
	fetchedAt time.Time
	fetched   bool // a read (successful or not) has happened
}

type cappedEntry struct {
	ceiling   string
	absolute  string
	latest    string
	fetchedAt time.Time
}

// ParseMaxRelease turns a parameter value into a ceiling: the trimmed value
// when it is a release tag (vX.Y.Z), "" (no ceiling) for anything else,
// including "none".
func ParseMaxRelease(value string) string {
	v := strings.TrimSpace(value)
	if IsRelease(v) {
		return v
	}
	return ""
}

// MaxRelease returns the current ceiling, or "" for none. It never fails; see
// the failure mode above.
func (r *Resolver) MaxRelease(ctx context.Context) string {
	if r.maxReleaseParam == "" {
		return ""
	}

	r.mu.Lock()
	st := r.maxRelease
	r.mu.Unlock()
	if st.fetched && r.now().Sub(st.fetchedAt) < r.maxReleaseTTL {
		return st.value
	}

	out, err := r.ssm.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String(r.maxReleaseParam)})
	var notFound *ssmtypes.ParameterNotFound
	switch {
	case err == nil:
		raw := ""
		if out.Parameter != nil {
			raw = aws.ToString(out.Parameter.Value)
		}
		st.value = ParseMaxRelease(raw)
		st.known = true
		if st.value == "" && !strings.EqualFold(strings.TrimSpace(raw), "none") {
			log.Printf("provisioner max release %s: value %q is not vX.Y.Z or none; no ceiling", r.maxReleaseParam, raw)
		}
	case errors.As(err, &notFound):
		st.value = ""
		st.known = true
	default:
		if st.known {
			log.Printf("provisioner max release %s: read failed, keeping last value %q: %v", r.maxReleaseParam, st.value, err)
		} else {
			log.Printf("provisioner max release %s: read failed and no earlier value; no ceiling: %v", r.maxReleaseParam, err)
		}
	}
	st.fetched = true
	st.fetchedAt = r.now()

	r.mu.Lock()
	r.maxRelease = st
	r.mu.Unlock()
	return st.value
}

// capLatest applies ceiling to absolute, the newest release. When absolute is
// above the ceiling, the registry's tags are listed to find the highest release
// at or below it (cached per image like the latest tag). If that listing fails,
// the last capped value for the same ceiling is served, else "" (unknown):
// callers then refuse to pick a release rather than exceed the ceiling.
func (r *Resolver) capLatest(ctx context.Context, image, absolute, ceiling string) string {
	if ceiling == "" || absolute == "" || CompareReleases(absolute, ceiling) <= 0 {
		return absolute
	}

	r.mu.Lock()
	entry, ok := r.capped[image]
	r.mu.Unlock()
	sameKey := ok && entry.ceiling == ceiling && entry.absolute == absolute
	if sameKey && r.now().Sub(entry.fetchedAt) < r.ttl {
		return entry.latest
	}

	tags, err := r.fetchTags(ctx, image)
	if err != nil {
		log.Printf("provisioner max release: listing %s tags to cap at %s failed: %v", image, ceiling, err)
		if ok && entry.ceiling == ceiling {
			return entry.latest
		}
		return ""
	}
	latest := highestSemverAtMost(tags, ceiling)

	r.mu.Lock()
	r.capped[image] = cappedEntry{ceiling: ceiling, absolute: absolute, latest: latest, fetchedAt: r.now()}
	r.mu.Unlock()
	return latest
}
