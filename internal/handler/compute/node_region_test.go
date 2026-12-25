package compute

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/pennsieve/account-service/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const home = "us-east-1"

// A request without a region, or for the service's own, is what it was
// before regions: never refused, whatever it asks for and on any provisioner.
func TestHomeRegionIsNeverRefused(t *testing.T) {
	for _, region := range []string{"", home} {
		assert.NoError(t, validateNodeRegion(home, region))
		assert.NoError(t, regionFeatures(home, region, "compliant", true, true))
		for _, tag := range []string{"latest", "v1.0.0", "v1.60.0", ""} {
			assert.NoError(t, regionProvisioner(home, region, "pennsieve/compute-node-aws-provisioner", tag), "region %q tag %q", region, tag)
		}
		tag, err := regionTeardownTag(home, models.DynamoDBNode{NodeRegion: region, ProvisionerImageTag: "v1.0.0"}, "latest", "")
		assert.NoError(t, err)
		assert.Equal(t, "latest", tag)
	}
}

func TestValidateNodeRegion(t *testing.T) {
	// Not offered until the environment lists it.
	t.Setenv(computeNodeRegionsEnv, "")
	assert.ErrorContains(t, validateNodeRegion(home, "af-south-1"), "cannot be created in region af-south-1")

	t.Setenv(computeNodeRegionsEnv, "eu-central-1, af-south-1")
	assert.NoError(t, validateNodeRegion(home, "af-south-1"))
	assert.ErrorContains(t, validateNodeRegion(home, "eu-west-3"), "cannot be created")
	assert.ErrorContains(t, validateNodeRegion(home, `x"; rm`), "not an AWS region")
}

// A typo in the list is not offered, and a region is listed once.
func TestAllowedNodeRegions(t *testing.T) {
	t.Setenv(computeNodeRegionsEnv, "")
	assert.Equal(t, []string{home}, allowedNodeRegions(home))
	t.Setenv(computeNodeRegionsEnv, " af-south-1, AF-SOUTH-1,af-south-1a ,, us-east-1,af-south-1,eu-central-1")
	assert.Equal(t, []string{home, "af-south-1", "eu-central-1"}, allowedNodeRegions(home))
}

// An older or floating provisioner, or another image, would deploy the node
// in its own region.
func TestRegionProvisioner(t *testing.T) {
	for _, tag := range []string{"v1.60.0", "1.60.0", "v1.61.2", "v2.0.0"} {
		assert.NoError(t, regionProvisioner(home, "af-south-1", defaultProvisionerImage, tag), tag)
	}
	assert.NoError(t, regionProvisioner(home, "af-south-1", "", "v1.60.0"))
	for _, tag := range []string{"v1.59.1", "latest", "", "v1.60", "v1.60.0-rc1"} {
		assert.ErrorContains(t, regionProvisioner(home, "af-south-1", defaultProvisionerImage, tag), "needs provisioner v1.60.0", tag)
	}
	assert.ErrorContains(t, regionProvisioner(home, "af-south-1", "pennsieve/compute-node-aws-provisioner", "v1.60.0"), "needs the provisioner")
}

func TestRegionFeatures(t *testing.T) {
	assert.NoError(t, regionFeatures(home, "af-south-1", "basic", false, true))
	assert.NoError(t, regionFeatures(home, "af-south-1", "secure", false, false))
	assert.ErrorContains(t, regionFeatures(home, "af-south-1", "compliant", false, false), "compliant")
	assert.ErrorContains(t, regionFeatures(home, "af-south-1", "basic", true, false), "LLM access")
	assert.ErrorContains(t, regionFeatures(home, "af-south-1", "secure", false, true), "notebook sessions")
}

// A delete runs the newest provisioner; for a node elsewhere only one that
// looks for the node in its region.
func TestRegionTeardownTag(t *testing.T) {
	away := models.DynamoDBNode{NodeRegion: "af-south-1", ProvisionerImageTag: "v1.60.0"}
	for _, c := range []struct {
		tags []string
		want string
	}{
		{[]string{"v1.62.0", "v1.63.0"}, "v1.62.0"}, // the pinned teardown tag
		{[]string{"latest", "v1.63.0"}, "v1.63.0"},  // the newest release
		{[]string{"latest", ""}, "v1.60.0"},         // unknown: the node's own
		{[]string{"v1.50.0", "v1.59.1"}, "v1.60.0"}, // both too old
	} {
		tag, err := regionTeardownTag(home, away, c.tags...)
		assert.NoError(t, err)
		assert.Equal(t, c.want, tag, "%v", c.tags)
	}
	away.ProvisionerImageTag = "latest"
	_, err := regionTeardownTag(home, away, "latest", "")
	assert.ErrorContains(t, err, "can only be deleted with provisioner v1.60.0")
}

func TestNodeRegionEnv(t *testing.T) {
	assert.Empty(t, nodeRegionEnv(""))
	env := nodeRegionEnv("af-south-1")
	if assert.Len(t, env, 1) {
		assert.Equal(t, "NODE_REGION", *env[0].Name)
		assert.Equal(t, "af-south-1", *env[0].Value)
	}
}

// Every launch of the provisioner hands it the node's region. The launch
// itself is skipped under test, so the handlers are checked by their source.
func TestEveryLaunchPassesTheRegion(t *testing.T) {
	for file, want := range map[string]string{
		"post_compute_nodes_handler.go":  "nodeRegionEnv(req.Region)",
		"put_compute_node_handler.go":    "nodeRegionEnv(computeNode.NodeRegion)",
		"delete_compute_node_handler.go": "nodeRegionEnv(computeNode.NodeRegion)",
		"post_update_config_handler.go":  "nodeRegionEnv(computeNode.NodeRegion)",
		"reprovision_phase2.go":          "nodeRegionEnv(node.NodeRegion)",
	} {
		src, err := os.ReadFile(file)
		require.NoError(t, err)
		assert.Contains(t, string(src), want, file)
	}
}

func TestRegionAndSigningRegion(t *testing.T) {
	url := "https://abc.lambda-url.eu-west-1.on.aws/"
	assert.Equal(t, "", models.DynamoDBNode{}.Region())
	assert.Equal(t, "eu-west-1", models.DynamoDBNode{ComputeNodeGatewayUrl: url}.Region())
	assert.Equal(t, "af-south-1", models.DynamoDBNode{NodeRegion: "af-south-1", ComputeNodeGatewayUrl: url}.Region())

	// Signed for the region the URL names; the record's when it names none.
	assert.Equal(t, home, models.DynamoDBNode{}.SigningRegion(home))
	assert.Equal(t, "af-south-1", models.DynamoDBNode{NodeRegion: "af-south-1"}.SigningRegion(home))
	assert.Equal(t, "eu-west-1", models.DynamoDBNode{NodeRegion: "af-south-1", ComputeNodeGatewayUrl: url}.SigningRegion(home))
	// Nothing that is not a region's name is signed for or put in a hostname.
	assert.Equal(t, home, models.DynamoDBNode{NodeRegion: "io#x"}.SigningRegion(home))
	assert.Equal(t, "", models.RegionFromGatewayURL("https://abc.lambda-url.io#x.on.aws/"))
}

func TestCheckEventRegion(t *testing.T) {
	t.Setenv(computeNodeRegionsEnv, "af-south-1")
	awayURL := "https://abc.lambda-url.af-south-1.on.aws/"
	for _, c := range []struct {
		name       string
		record     string
		event      ComputeNodeEvent
		wantRecord string
		wantErr    bool
	}{
		{"old node, old provisioner", "", ComputeNodeEvent{}, "", false},
		{"old node takes the event's region", "", ComputeNodeEvent{Region: home}, home, false},
		{"old node takes the gateway's region", "", ComputeNodeEvent{ComputeNodeGatewayUrl: awayURL}, "af-south-1", false},
		{"a region the service doesn't know is not kept", "", ComputeNodeEvent{Region: "eu-west-3"}, "", false},
		{"nor something that is no region", "", ComputeNodeEvent{Region: "io#x"}, "", false},
		{"home node, same region", home, ComputeNodeEvent{Region: home}, home, false},
		{"home node, old provisioner", home, ComputeNodeEvent{}, home, false},
		{"home node built elsewhere", home, ComputeNodeEvent{Region: "af-south-1"}, home, true},
		{"away node, same region", "af-south-1", ComputeNodeEvent{Region: "af-south-1"}, "af-south-1", false},
		{"away node, region from the gateway", "af-south-1", ComputeNodeEvent{ComputeNodeGatewayUrl: awayURL}, "af-south-1", false},
		{"away node built at home", "af-south-1", ComputeNodeEvent{Region: home}, "af-south-1", true},
		{"away node, provisioner that reports none", "af-south-1", ComputeNodeEvent{}, "af-south-1", true},
	} {
		n := models.DynamoDBNode{Uuid: "node-1", NodeRegion: c.record}
		err := checkEventRegion(home, &n, c.event)
		assert.Equal(t, c.wantErr, err != nil, "%s: %v", c.name, err)
		assert.Equal(t, c.wantRecord, n.NodeRegion, c.name)
	}
}

// A node that was not built in the region it was created for is Failed, not
// Enabled; one that was is Enabled as before.
func TestEventForAnotherRegionFailsTheNode(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		eventRegion, want string
	}{
		{"af-south-1", "Enabled"},
		{home, "Failed"},
		{"", "Failed"},
	} {
		node := heldNode("job-a", time.Now())
		node.NodeRegion = "af-south-1"
		store := &memNodeStore{nodes: map[string]models.DynamoDBNode{"node-1": node}}
		detail, _ := json.Marshal(ComputeNodeEvent{Action: "UPDATE", ComputeNodeId: "node-1", JobId: "job-a", Region: c.eventRegion})
		require.NoError(t, handleUpdateComplete(ctx, store, detail))
		assert.Equal(t, c.want, store.nodes["node-1"].Status, "update, event region %q", c.eventRegion)
		assert.Equal(t, "af-south-1", store.nodes["node-1"].NodeRegion)

		node.Status = "Pending"
		store.nodes["node-1"] = node
		detail, _ = json.Marshal(ComputeNodeEvent{Action: "CREATE", ComputeNodeId: "node-1", JobId: "job-a", Region: c.eventRegion, ComputeNodeGatewayUrl: "https://gw"})
		require.NoError(t, handleProvisioningComplete(ctx, store, detail))
		assert.Equal(t, c.want, store.nodes["node-1"].Status, "create, event region %q", c.eventRegion)
	}

	// A node from before regions gets its region from the event.
	store := &memNodeStore{nodes: map[string]models.DynamoDBNode{"node-1": heldNode("job-a", time.Now())}}
	detail, _ := json.Marshal(ComputeNodeEvent{Action: "UPDATE", ComputeNodeId: "node-1", JobId: "job-a", Region: home})
	require.NoError(t, handleUpdateComplete(ctx, store, detail))
	assert.Equal(t, "Enabled", store.nodes["node-1"].Status)
	assert.Equal(t, home, store.nodes["node-1"].NodeRegion)
}

// A region is an AWS region: a node in another kind of account has none, and
// the region rules are not about it.
func TestRegionIsForAWSAccounts(t *testing.T) {
	for _, accountType := range []string{"", "aws", "AWS", " Aws "} {
		if !isAWSAccount(accountType) {
			t.Errorf("isAWSAccount(%q) = false", accountType)
		}
		if err := regionForAccount(accountType, "af-south-1"); err != nil {
			t.Errorf("region refused for account type %q: %v", accountType, err)
		}
	}
	for _, accountType := range []string{"local", "agent", "azure", "gcp"} {
		if isAWSAccount(accountType) {
			t.Errorf("isAWSAccount(%q) = true", accountType)
		}
		if err := regionForAccount(accountType, "af-south-1"); err == nil {
			t.Errorf("region accepted for account type %q", accountType)
		}
		// Without a region there is nothing to refuse.
		if err := regionForAccount(accountType, ""); err != nil {
			t.Errorf("account type %q without a region refused: %v", accountType, err)
		}
	}

	// Its provisioner's events neither give it a region nor fail it.
	t.Setenv(computeNodeRegionsEnv, "af-south-1")
	node := models.DynamoDBNode{Uuid: "n", AccountType: "local"}
	event := ComputeNodeEvent{Region: "af-south-1", ComputeNodeGatewayUrl: "https://abc.lambda-url.af-south-1.on.aws/"}
	if err := checkEventRegion(home, &node, event); err != nil || node.NodeRegion != "" {
		t.Errorf("checkEventRegion on a local node: err %v, region %q; want none", err, node.NodeRegion)
	}
}
