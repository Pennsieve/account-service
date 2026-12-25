package compute

import (
	"fmt"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/pennsieve/account-service/internal/dockerhub"
	"github.com/pennsieve/account-service/internal/models"
)

// A compute node is deployed in one AWS region, chosen when it is created
// (the create request's region) and never changed. A node created without
// one, as every node before regions was, is in the service's own region
// (home); its record gets that region from the provisioner's event.

// computeNodeRegionsEnv lists the regions a node may be created in besides
// the service's own (comma-separated). Empty: the service's own region only.
const computeNodeRegionsEnv = "COMPUTE_NODE_REGIONS"

// minRegionProvisionerVersion is the first provisioner release that deploys
// a node in the region it is given (NODE_REGION). An older one ignores it and
// deploys in its own region, so a node outside the service's region is never
// handed to one.
const minRegionProvisionerVersion = "v1.60.0"

// serviceRegion is the service's own region where no AWS config is at hand
// (the event handlers). Lambda sets AWS_REGION; the fallback is the test
// configuration's region.
func serviceRegion() string {
	if r := os.Getenv("AWS_REGION"); r != "" {
		return r
	}
	return "us-east-1"
}

// allowedNodeRegions is the service's own region, first, and those of
// COMPUTE_NODE_REGIONS. An entry that is not a region's name is left out, so
// a typo is not offered and then refused.
func allowedNodeRegions(home string) []string {
	regions := []string{home}
	for _, r := range strings.Split(os.Getenv(computeNodeRegionsEnv), ",") {
		r = strings.TrimSpace(r)
		switch {
		case r == "" || slices.Contains(regions, r):
		case !models.IsRegionName(r):
			log.Printf("Ignoring %q in %s: not an AWS region", r, computeNodeRegionsEnv)
		default:
			regions = append(regions, r)
		}
	}
	return regions
}

// isAWSAccount is whether an account's type is AWS. A region is an AWS
// region, so only a node in an AWS account has one: a node of another kind
// (one run by the Pennsieve Agent, say) is not somewhere a region names, and
// none of the rules below are about it. An account without a type is from
// before types were kept, when every account was AWS.
func isAWSAccount(accountType string) bool {
	t := strings.TrimSpace(accountType)
	return t == "" || strings.EqualFold(t, "aws")
}

// regionForAccount refuses a region for a node that is not in an AWS account.
func regionForAccount(accountType, region string) error {
	if region == "" || isAWSAccount(accountType) {
		return nil
	}
	return fmt.Errorf("a region can only be chosen for a compute node in an AWS account (this account's type is %s)", accountType)
}

func outsideHome(home, region string) bool {
	return region != "" && region != home
}

// validateNodeRegion returns why a node can't be created in region, or nil.
// No region, or the service's own, is never refused.
func validateNodeRegion(home, region string) error {
	if !outsideHome(home, region) {
		return nil
	}
	if !models.IsRegionName(region) {
		return fmt.Errorf("region %q is not an AWS region", region)
	}
	if allowed := allowedNodeRegions(home); !slices.Contains(allowed, region) {
		return fmt.Errorf("compute nodes cannot be created in region %s (available: %s)", region, strings.Join(allowed, ", "))
	}
	return nil
}

// regionTagOK is whether a provisioner tag is a release that deploys a node
// in the region it is given. A floating tag (latest) can't be told.
func regionTagOK(tag string) bool {
	return dockerhub.IsRelease(tag) && dockerhub.CompareReleases(tag, minRegionProvisionerVersion) >= 0
}

// regionProvisioner refuses to hand a node outside the service's region to a
// provisioner that would not keep it there: another image than the
// platform's, whose releases the minimum version is about, or too old a tag.
func regionProvisioner(home, region, image, tag string) error {
	if !outsideHome(home, region) {
		return nil
	}
	if image != "" && image != defaultProvisionerImage {
		return fmt.Errorf("a compute node in region %s needs the provisioner %s (asked for %s)", region, defaultProvisionerImage, image)
	}
	if !regionTagOK(tag) {
		return fmt.Errorf("a compute node in region %s needs provisioner %s or newer (asked for %s)", region, minRegionProvisionerVersion, tag)
	}
	return nil
}

// regionTeardownTag is the provisioner tag a node is deleted with. A delete
// runs the newest provisioner (tags, in order of preference) whatever the
// node is on; for a node outside the service's region that must also be one
// that looks for the node where it is. An older one would find nothing in its
// own region, report the node deleted, and leave it behind.
func regionTeardownTag(home string, node models.DynamoDBNode, tags ...string) (string, error) {
	if !outsideHome(home, node.NodeRegion) {
		return tags[0], nil
	}
	for _, tag := range append(tags, node.ProvisionerImageTag) {
		if regionTagOK(tag) {
			return tag, nil
		}
	}
	return "", fmt.Errorf("a compute node in region %s can only be deleted with provisioner %s or newer, and none is known (%s)", node.NodeRegion, minRegionProvisionerVersion, strings.Join(tags, ", "))
}

// regionFeatures refuses what a node outside the service's region can't have
// yet. It is checked again whenever a node's configuration changes.
func regionFeatures(home, region, deploymentMode string, llm, interactive bool) error {
	if !outsideHome(home, region) {
		return nil
	}
	switch {
	case deploymentMode == "compliant":
		return fmt.Errorf("compliant compute nodes are only available in %s for now", home)
	case llm:
		return fmt.Errorf("LLM access is only available on compute nodes in %s for now", home)
	case deploymentMode == "secure" && interactive:
		return fmt.Errorf("notebook sessions on secure compute nodes are only available in %s for now: use a basic node, or no sessions", home)
	}
	return nil
}

// nodeRegionEnv is the provisioner's NODE_REGION for a node in region: none
// for a node whose region is not known yet (its provisioner then uses its own).
func nodeRegionEnv(region string) []types.KeyValuePair {
	if region == "" {
		return nil
	}
	return []types.KeyValuePair{{Name: aws.String("NODE_REGION"), Value: aws.String(region)}}
}

// checkEventRegion compares the region a provisioner's CREATE or UPDATE event
// says the node is in (its region field, else the one its gateway URL names)
// with the node's record.
//
// A record without a region (a node from before regions) takes the event's,
// when it is one the service knows. A record with one is never changed: an
// event that names another region, or for a node outside the service's region
// names none, is an error. The node is then not where its record says, and
// must not be shown as working there. A node that is not in an AWS account
// has no region, and is left as it is.
func checkEventRegion(home string, node *models.DynamoDBNode, event ComputeNodeEvent) error {
	if !isAWSAccount(node.AccountType) {
		return nil
	}
	urlRegion := models.RegionFromGatewayURL(event.ComputeNodeGatewayUrl)
	actual := event.Region
	if !models.IsRegionName(actual) {
		actual = urlRegion
	}
	if node.NodeRegion == "" {
		switch {
		case actual == "":
		case actual == urlRegion || slices.Contains(allowedNodeRegions(home), actual):
			node.NodeRegion = actual
		default:
			log.Printf("Node %s: ignoring region %q of its provisioner's event: not a region nodes are created in", node.Uuid, actual)
		}
		return nil
	}
	if actual == node.NodeRegion || (actual == "" && !outsideHome(home, node.NodeRegion)) {
		return nil
	}
	return fmt.Errorf("node %s was created for region %s but its provisioner reports region %q", node.Uuid, node.NodeRegion, actual)
}
