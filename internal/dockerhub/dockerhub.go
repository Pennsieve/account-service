// Package dockerhub resolves the latest released version tag for the private
// provisioner images on Docker Hub. The GET /compute-nodes endpoint uses it to
// tell the frontend whether a node's pinned provisioner tag is behind the
// newest real vX.Y.Z release.
//
// Docker Hub repos are private, so we authenticate with the same credentials the
// ECS provisioner uses (a Secrets Manager secret holding {"username","password"})
// via the registry v2 token flow. Results are cached in-process so the
// frequently-called list endpoint stays fast and we don't hit Docker Hub rate
// limits; on a lookup error we serve the last good (stale) value rather than
// failing the caller.
//
// Where PROVISIONER_IMAGE_REGISTRY is set (clin), the provisioner images come
// from that account's own ECR instead, and tags are listed there.
//
// An optional maximum release (PROVISIONER_MAX_RELEASE_PARAM, an SSM parameter
// holding vX.Y.Z or "none") caps what LatestVersion reports, so a new
// provisioner release is not adopted until an operator raises the ceiling. The
// cap is applied at read time: the shared latest-tag cache keeps holding the
// absolute newest release. See maxrelease.go.
package dockerhub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

const (
	authURL     = "https://auth.docker.io/token"
	registryURL = "https://registry-1.docker.io"
	// defaultTTL bounds how long a warm container reuses a tag before re-reading
	// the shared SSM cache. The scheduled refresher (health-checker) is the real
	// freshness driver; this just limits per-container SSM reads.
	defaultTTL = 5 * time.Minute

	// whitelistParam enumerates the provisioner images to track (shared with the
	// POST handler's image whitelist).
	whitelistParam = "/%s/account-service/provisioner-images-whitelist"
	// latestTagParam is the shared cache the refresher writes and GET reads.
	latestTagParam = "/%s/account-service/provisioner-latest-tag/%s"
)

// semverTag matches a real release tag: an optional leading "v" followed by
// MAJOR.MINOR.PATCH. Tags like "latest" or "v1.2" are intentionally excluded.
var semverTag = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)

// SecretsAPI is the subset of the Secrets Manager client used here.
type SecretsAPI interface {
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, optFns ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// SSMAPI is the subset of the SSM client used here. GetParameter backs the
// shared read cache; PutParameter is the refresher's write.
type SSMAPI interface {
	GetParameter(ctx context.Context, in *ssm.GetParameterInput, optFns ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
	PutParameter(ctx context.Context, in *ssm.PutParameterInput, optFns ...func(*ssm.Options)) (*ssm.PutParameterOutput, error)
}

// ECRAPI is the subset of the ECR client used to list a repo's tags.
type ECRAPI interface {
	ListImages(ctx context.Context, in *ecr.ListImagesInput, optFns ...func(*ecr.Options)) (*ecr.ListImagesOutput, error)
}

// HTTPClient is the subset of *http.Client used here (for testing).
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

type cacheEntry struct {
	latest    string
	fetchedAt time.Time
}

// Resolver resolves the latest semver tag per image across three tiers: an
// in-process map (L1), a shared SSM parameter (L2, written by the scheduled
// refresher), and a direct Docker Hub lookup (fallback / refresher source).
type Resolver struct {
	sm        SecretsAPI
	ssm       SSMAPI
	ecr       ECRAPI // set: list tags in this account's ECR instead of Docker Hub
	http      HTTPClient
	secretArn string
	env       string
	ttl       time.Duration
	now       func() time.Time

	mu    sync.Mutex
	cache map[string]cacheEntry
	creds *dockerCreds // resolved lazily, then reused

	// Maximum-release ceiling (see maxrelease.go). maxReleaseParam empty
	// disables the feature entirely (no SSM reads).
	maxReleaseParam string
	maxReleaseTTL   time.Duration
	maxRelease      maxReleaseState
	capped          map[string]cappedEntry
}

type dockerCreds struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// NewResolver builds a resolver. secretArn is the Secrets Manager secret holding
// the Docker Hub username/password; env is the deployment environment used to
// build SSM parameter paths.
func NewResolver(sm SecretsAPI, ssmClient SSMAPI, secretArn, env string) *Resolver {
	if env == "" {
		env = "dev"
	}
	return &Resolver{
		sm:        sm,
		ssm:       ssmClient,
		http:      &http.Client{Timeout: 10 * time.Second},
		secretArn: secretArn,
		env:       env,
		ttl:       defaultTTL,
		now:       time.Now,
		cache:     make(map[string]cacheEntry),

		maxReleaseTTL: defaultMaxReleaseTTL,
		capped:        make(map[string]cappedEntry),
	}
}

// NewECRResolver builds a resolver that lists tags in this account's ECR.
func NewECRResolver(ecrClient ECRAPI, ssmClient SSMAPI, env string) *Resolver {
	r := NewResolver(nil, ssmClient, "", env)
	r.ecr = ecrClient
	return r
}

// NewResolverFromEnv uses ECR when PROVISIONER_IMAGE_REGISTRY is set, and
// Docker Hub with DOCKER_HUB_CREDENTIALS_SECRET_ARN otherwise.
// PROVISIONER_MAX_RELEASE_PARAM, when set, names the max-release ceiling
// parameter.
func NewResolverFromEnv(cfg aws.Config) *Resolver {
	var r *Resolver
	if os.Getenv("PROVISIONER_IMAGE_REGISTRY") != "" {
		r = NewECRResolver(ecr.NewFromConfig(cfg), ssm.NewFromConfig(cfg), os.Getenv("ENV"))
	} else {
		r = NewResolver(secretsmanager.NewFromConfig(cfg), ssm.NewFromConfig(cfg), os.Getenv("DOCKER_HUB_CREDENTIALS_SECRET_ARN"), os.Getenv("ENV"))
	}
	r.maxReleaseParam = os.Getenv("PROVISIONER_MAX_RELEASE_PARAM")
	return r
}

// LatestVersion returns the highest real vX.Y.Z tag for image (e.g.
// "pennsieve/compute-node-aws-provisioner-v2") on the read path used by GET
// /compute-nodes. It checks the in-process cache, then the shared SSM cache, and
// only as a last resort queries Docker Hub directly (self-healing if the
// scheduled refresher hasn't populated SSM yet). An empty string means
// "unknown" — callers should treat that as "can't determine" and not flag.
//
// With a maximum release set, the result is the highest release at or below
// it (see capLatest).
func (r *Resolver) LatestVersion(ctx context.Context, image string) string {
	return r.capLatest(ctx, image, r.absoluteLatest(ctx, image), r.MaxRelease(ctx))
}

// absoluteLatest is the newest release regardless of any ceiling: the value the
// shared SSM cache holds.
func (r *Resolver) absoluteLatest(ctx context.Context, image string) string {
	// L1: in-process cache.
	r.mu.Lock()
	entry, ok := r.cache[image]
	fresh := ok && r.now().Sub(entry.fetchedAt) < r.ttl
	r.mu.Unlock()
	if fresh {
		return entry.latest
	}

	// L2: shared SSM cache.
	if latest, ok := r.ssmGet(ctx, image); ok {
		r.store(image, latest)
		return latest
	}

	// Fallback: query Docker Hub directly and best-effort seed the shared cache.
	latest, err := r.fetchLatest(ctx, image)
	if err != nil {
		return entry.latest // serve stale (possibly "") rather than failing the caller
	}
	r.store(image, latest)
	r.ssmPut(ctx, image, latest)
	return latest
}

// Refresh queries Docker Hub for the latest tag and writes it to the shared SSM
// cache, updating the in-process cache too. This is the scheduled refresher's
// entry point (called from the health-checker). Returns the resolved tag.
func (r *Resolver) Refresh(ctx context.Context, image string) (string, error) {
	latest, err := r.fetchLatest(ctx, image)
	if err != nil {
		return "", err
	}
	if err := r.ssmPut(ctx, image, latest); err != nil {
		return latest, err
	}
	r.store(image, latest)
	return latest, nil
}

// RefreshAll refreshes every image in the provisioner whitelist. It refreshes
// all images even if some fail, returning the first error encountered.
func (r *Resolver) RefreshAll(ctx context.Context) error {
	images, err := r.whitelistImages(ctx)
	if err != nil {
		return err
	}
	var firstErr error
	for _, image := range images {
		if _, err := r.Refresh(ctx, image); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (r *Resolver) store(image, latest string) {
	r.mu.Lock()
	r.cache[image] = cacheEntry{latest: latest, fetchedAt: r.now()}
	r.mu.Unlock()
}

// ssmGet reads the cached latest tag for image. ok is false on a missing
// parameter, any error, or a value that isn't a real vX.Y.Z tag — the last case
// covers the Terraform-seeded "dummy" placeholder before the first refresh, so
// callers fall through to Docker Hub and self-heal rather than surfacing junk.
func (r *Resolver) ssmGet(ctx context.Context, image string) (string, bool) {
	out, err := r.ssm.GetParameter(ctx, &ssm.GetParameterInput{
		Name: aws.String(fmt.Sprintf(latestTagParam, r.env, image)),
	})
	if err != nil || out.Parameter == nil || out.Parameter.Value == nil {
		return "", false
	}
	value := *out.Parameter.Value
	if !semverTag.MatchString(value) {
		return "", false
	}
	return value, true
}

func (r *Resolver) ssmPut(ctx context.Context, image, latest string) error {
	_, err := r.ssm.PutParameter(ctx, &ssm.PutParameterInput{
		Name:      aws.String(fmt.Sprintf(latestTagParam, r.env, image)),
		Value:     aws.String(latest),
		Type:      ssmtypes.ParameterTypeString,
		Overwrite: aws.Bool(true),
	})
	if err != nil {
		return fmt.Errorf("write latest-tag cache for %s: %w", image, err)
	}
	return nil
}

func (r *Resolver) whitelistImages(ctx context.Context) ([]string, error) {
	out, err := r.ssm.GetParameter(ctx, &ssm.GetParameterInput{
		Name: aws.String(fmt.Sprintf(whitelistParam, r.env)),
	})
	if err != nil {
		return nil, fmt.Errorf("read provisioner whitelist: %w", err)
	}
	if out.Parameter == nil || out.Parameter.Value == nil {
		return nil, fmt.Errorf("provisioner whitelist parameter is empty")
	}
	var images []string
	for _, img := range strings.Split(*out.Parameter.Value, ",") {
		if trimmed := strings.TrimSpace(img); trimmed != "" {
			images = append(images, trimmed)
		}
	}
	return images, nil
}

func (r *Resolver) fetchLatest(ctx context.Context, image string) (string, error) {
	tags, err := r.fetchTags(ctx, image)
	if err != nil {
		return "", err
	}
	return highestSemver(tags), nil
}

// fetchTags lists every tag of image in the source registry (ECR or Docker Hub).
func (r *Resolver) fetchTags(ctx context.Context, image string) ([]string, error) {
	if r.ecr != nil {
		return r.listECRTags(ctx, image)
	}

	creds, err := r.getCreds(ctx)
	if err != nil {
		return nil, err
	}

	token, err := r.getToken(ctx, image, creds)
	if err != nil {
		return nil, err
	}

	return r.listTags(ctx, image, token)
}

func (r *Resolver) getCreds(ctx context.Context) (*dockerCreds, error) {
	r.mu.Lock()
	if r.creds != nil {
		c := r.creds
		r.mu.Unlock()
		return c, nil
	}
	r.mu.Unlock()

	if r.secretArn == "" {
		return nil, fmt.Errorf("docker hub credentials secret arn not configured")
	}

	out, err := r.sm.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{
		SecretId: aws.String(r.secretArn),
	})
	if err != nil {
		return nil, fmt.Errorf("get docker hub credentials: %w", err)
	}
	if out.SecretString == nil {
		return nil, fmt.Errorf("docker hub credentials secret is empty")
	}
	var creds dockerCreds
	if err := json.Unmarshal([]byte(*out.SecretString), &creds); err != nil {
		return nil, fmt.Errorf("unmarshal docker hub credentials: %w", err)
	}
	if creds.Username == "" || creds.Password == "" {
		return nil, fmt.Errorf("docker hub credentials missing username or password")
	}

	r.mu.Lock()
	r.creds = &creds
	r.mu.Unlock()
	return &creds, nil
}

func (r *Resolver) getToken(ctx context.Context, image string, creds *dockerCreds) (string, error) {
	q := url.Values{}
	q.Set("service", "registry.docker.io")
	q.Set("scope", fmt.Sprintf("repository:%s:pull", image))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, authURL+"?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	basic := base64.StdEncoding.EncodeToString([]byte(creds.Username + ":" + creds.Password))
	req.Header.Set("Authorization", "Basic "+basic)

	resp, err := r.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("request docker hub token: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("docker hub token request returned %d", resp.StatusCode)
	}

	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("decode docker hub token: %w", err)
	}
	if body.Token == "" {
		return "", fmt.Errorf("docker hub token response empty")
	}
	return body.Token, nil
}

func (r *Resolver) listTags(ctx context.Context, image, token string) ([]string, error) {
	reqURL := fmt.Sprintf("%s/v2/%s/tags/list?n=1000", registryURL, image)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := r.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list docker hub tags: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return nil, fmt.Errorf("docker hub tags/list returned %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}

	var body struct {
		Tags []string `json:"tags"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode docker hub tags: %w", err)
	}
	return body.Tags, nil
}

func (r *Resolver) listECRTags(ctx context.Context, image string) ([]string, error) {
	var tags []string
	p := ecr.NewListImagesPaginator(r.ecr, &ecr.ListImagesInput{
		RepositoryName: aws.String(image),
		Filter:         &ecrtypes.ListImagesFilter{TagStatus: ecrtypes.TagStatusTagged},
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list ecr tags for %s: %w", image, err)
		}
		for _, id := range page.ImageIds {
			if id.ImageTag != nil {
				tags = append(tags, *id.ImageTag)
			}
		}
	}
	return tags, nil
}

// highestSemver returns the highest vX.Y.Z tag (preserving its original "v"
// prefix form), or "" if none of the tags are real release versions.
func highestSemver(tags []string) string {
	return highestSemverAtMost(tags, "")
}

// highestSemverAtMost returns the highest vX.Y.Z tag that is <= ceiling
// (ceiling "" means no limit), or "" if there is none.
func highestSemverAtMost(tags []string, ceiling string) string {
	var versions []string
	for _, t := range tags {
		if !IsRelease(t) {
			continue
		}
		if ceiling != "" && CompareReleases(t, ceiling) > 0 {
			continue
		}
		versions = append(versions, t)
	}
	if len(versions) == 0 {
		return ""
	}
	sort.SliceStable(versions, func(i, j int) bool {
		return CompareReleases(versions[i], versions[j]) > 0
	})
	return versions[0]
}

// IsRelease reports whether tag is a real vX.Y.Z release tag.
func IsRelease(tag string) bool {
	return semverTag.MatchString(tag)
}

// CompareReleases compares two release tags numerically (an optional leading
// "v" is ignored): -1 if a < b, 0 if equal, 1 if a > b. Both must satisfy
// IsRelease; a non-release sorts below every release.
func CompareReleases(a, b string) int {
	pa, okA := parseRelease(a)
	pb, okB := parseRelease(b)
	switch {
	case !okA && !okB:
		return 0
	case !okA:
		return -1
	case !okB:
		return 1
	}
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func parseRelease(tag string) ([3]int, bool) {
	m := semverTag.FindStringSubmatch(tag)
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i := 0; i < 3; i++ {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}

// IsOutdated reports whether a node running currentTag should be nudged to
// update to latest. latest == "" means "unknown" → never flag. When the node's
// tag is an older semver it is outdated; per product decision, any non-semver
// tag (e.g. the floating "latest") is also flagged so nodes get pinned to a real
// release.
func IsOutdated(currentTag, latest string) bool {
	if latest == "" {
		return false
	}
	if !IsRelease(currentTag) {
		return true // floating / non-release tag — nudge to pin
	}
	if !IsRelease(latest) {
		return false
	}
	return CompareReleases(currentTag, latest) < 0
}
