package compute

import (
	"context"
	stderrors "errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/pennsieve/account-service/internal/dockerhub"
	"github.com/pennsieve/account-service/internal/errors"
	"github.com/pennsieve/account-service/internal/models"
)

// defaultProvisionerImage mirrors the default in post_compute_nodes_handler.go;
// legacy nodes stored before ProvisionerImage was persisted have an empty value.
const defaultProvisionerImage = "pennsieve/compute-node-aws-provisioner-v2"

// resolver is a process-wide singleton so its tag cache survives across warm
// Lambda invocations (built once on first use).
var (
	resolverOnce sync.Once
	resolver     *dockerhub.Resolver
)

func getResolver(cfg aws.Config) *dockerhub.Resolver {
	resolverOnce.Do(func() {
		resolver = dockerhub.NewResolverFromEnv(cfg)
	})
	return resolver
}

// provisionerImageRef returns the container image to run for image:tag, and the
// tag it resolved to. With PROVISIONER_IMAGE_REGISTRY set (clin), that is the
// tag's digest in this account's ECR. ECR tags there are immutable, so there is
// no floating "latest": it resolves to the newest release.
//
// With a maximum release set, a non-release tag (e.g. a node stored with the
// floating "latest") resolves to the highest release at or below the ceiling
// instead of floating past it. A stored release tag is used as is, even above
// the ceiling: re-provisioning a node at the version it already runs adopts
// nothing new. Requested tags are checked earlier by gateProvisionerTag.
func provisionerImageRef(ctx context.Context, cfg aws.Config, image, tag string) (string, string, error) {
	if !dockerhub.IsRelease(tag) {
		r := getResolver(cfg)
		if ceiling := r.MaxRelease(ctx); ceiling != "" {
			latest := r.LatestVersion(ctx, image)
			if latest == "" {
				return "", "", fmt.Errorf("no release of %s at or below the maximum release %s could be resolved", image, ceiling)
			}
			tag = latest
		}
	}

	registry := os.Getenv("PROVISIONER_IMAGE_REGISTRY")
	if registry == "" {
		return fmt.Sprintf("%s:%s", image, tag), tag, nil
	}

	if tag == "" || tag == "latest" {
		latest := getResolver(cfg).LatestVersion(ctx, image)
		if latest == "" {
			return "", "", fmt.Errorf("no released tag of %s in ECR", image)
		}
		tag = latest
	}

	out, err := ecr.NewFromConfig(cfg).DescribeImages(ctx, &ecr.DescribeImagesInput{
		RepositoryName: aws.String(image),
		ImageIds:       []ecrtypes.ImageIdentifier{{ImageTag: aws.String(tag)}},
	})
	if err != nil {
		return "", "", fmt.Errorf("look up %s:%s in ECR: %w", image, tag, err)
	}
	if len(out.ImageDetails) == 0 || out.ImageDetails[0].ImageDigest == nil {
		return "", "", fmt.Errorf("%s:%s not found in ECR", image, tag)
	}
	return fmt.Sprintf("%s/%s@%s", registry, image, *out.ImageDetails[0].ImageDigest), tag, nil
}

// resolveDefaultProvisionerTag returns the newest released vX.Y.Z tag for image,
// used when a create/update request omits the provisioner tag so new nodes are
// pinned to a real release. The floating "latest" tag is only a last resort when
// the release can't be determined.
func resolveDefaultProvisionerTag(ctx context.Context, cfg aws.Config, image string) string {
	if image == "" {
		image = defaultProvisionerImage
	}
	if latest := getResolver(cfg).LatestVersion(ctx, image); latest != "" {
		return latest
	}
	log.Printf("could not resolve latest provisioner release for %s; falling back to 'latest'", image)
	return "latest"
}

// annotateLatestVersions fills LatestVersion/UpdateAvailable on each node by
// looking up the newest released provisioner tag (cached per
// image), and returns the latest tag for the default provisioner image so the
// list response can report it even when there are no nodes. It degrades
// gracefully: if a lookup fails, LatestVersion stays empty and UpdateAvailable
// stays false — the list call never fails over this.
func annotateLatestVersions(ctx context.Context, cfg aws.Config, nodes []models.Node) string {
	r := getResolver(cfg)

	latestByImage := map[string]string{
		defaultProvisionerImage: r.LatestVersion(ctx, defaultProvisionerImage),
	}
	for i := range nodes {
		image := nodes[i].ProvisionerImage
		if image == "" {
			image = defaultProvisionerImage
		}
		latest, ok := latestByImage[image]
		if !ok {
			latest = r.LatestVersion(ctx, image)
			latestByImage[image] = latest
		}
		nodes[i].LatestVersion = latest
		// A node already being updated isn't offered another update.
		nodes[i].UpdateAvailable = nodes[i].PendingProvisionerImageTag == "" && dockerhub.IsOutdated(nodes[i].ProvisionerImageTag, latest)
	}
	return latestByImage[defaultProvisionerImage]
}

// releaseGate is the part of the resolver gateProvisionerTag needs.
type releaseGate interface {
	MaxRelease(ctx context.Context) string
	LatestVersion(ctx context.Context, image string) string
}

// errAboveMaxRelease refuses a requested provisioner tag newer than the
// operator-set maximum release.
type errAboveMaxRelease struct {
	tag, ceiling string
}

func (e *errAboveMaxRelease) Error() string {
	return fmt.Sprintf("provisioner release %s is not allowed: the maximum release allowed in this environment is %s", e.tag, e.ceiling)
}

// errNoReleaseUnderCeiling means a ceiling is set but no release at or below
// it could be resolved (registry unreachable, or no such release exists).
type errNoReleaseUnderCeiling struct {
	image, ceiling string
}

func (e *errNoReleaseUnderCeiling) Error() string {
	return fmt.Sprintf("no release of %s at or below the maximum release %s could be resolved", e.image, e.ceiling)
}

// gateProvisionerTag applies the maximum release to the provisioner tag of a
// create/update request (after defaulting). Without a ceiling the tag is
// returned unchanged. With one, a release tag above it is refused, a release
// tag at or below it is kept, and a non-release tag (e.g. "latest") resolves to
// the highest release at or below the ceiling.
func gateProvisionerTag(ctx context.Context, g releaseGate, image, tag string) (string, error) {
	ceiling := g.MaxRelease(ctx)
	if ceiling == "" {
		return tag, nil
	}
	if image == "" {
		image = defaultProvisionerImage
	}
	if dockerhub.IsRelease(tag) {
		if dockerhub.CompareReleases(tag, ceiling) > 0 {
			return "", &errAboveMaxRelease{tag: tag, ceiling: ceiling}
		}
		return tag, nil
	}
	latest := g.LatestVersion(ctx, image)
	if latest == "" {
		return "", &errNoReleaseUnderCeiling{image: image, ceiling: ceiling}
	}
	return latest, nil
}

// provisionerTagErrorResponse maps a gateProvisionerTag error to a response:
// 400 for a tag above the ceiling, 503 when no allowed release resolves.
func provisionerTagErrorResponse(handlerName string, err error) events.APIGatewayV2HTTPResponse {
	status := http.StatusServiceUnavailable
	var above *errAboveMaxRelease
	if stderrors.As(err, &above) {
		status = http.StatusBadRequest
	}
	return events.APIGatewayV2HTTPResponse{
		StatusCode: status,
		Body:       errors.ComputeHandlerError(handlerName, err),
	}
}
