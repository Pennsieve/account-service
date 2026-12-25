package compute

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/pennsieve/account-service/internal/interactivedns"
	"github.com/pennsieve/account-service/internal/noderecords"
	"github.com/pennsieve/account-service/internal/store_dynamodb"
	"github.com/pennsieve/account-service/internal/utils"
)

// ComputeNodeEvent represents the event from the provisioner
type ComputeNodeEvent struct {
	Action                string `json:"action"`
	ComputeNodeId         string `json:"computeNodeId"`
	Identifier            string `json:"identifier"`
	Name                  string `json:"name,omitempty"`
	ComputeNodeGatewayUrl string `json:"computeNodeGatewayUrl,omitempty"`
	EfsId                 string `json:"efsId,omitempty"`
	QueueUrl              string `json:"queueUrl,omitempty"`
	WorkflowManagerTag    string `json:"workflowManagerTag,omitempty"`
	ProvisionerImage      string `json:"provisionerImage,omitempty"`
	ProvisionerImageTag   string `json:"provisionerImageTag,omitempty"`
	CreatedAt             string `json:"createdAt,omitempty"`
	// JobId is the provisioner job that reports (PROVISIONER_JOB_ID); empty
	// from a provisioner that predates job ids.
	JobId string `json:"jobId,omitempty"`

	// Interactive (Jupyter) session subdomain delegation. Present when the node
	// enabled interactive sessions; account-service upserts the NS record in the
	// Pennsieve parent zone so {accountKey}.compute.pennsieve.net resolves.
	InteractiveZoneName        string   `json:"interactiveZoneName,omitempty"`
	InteractiveZoneNameServers []string `json:"interactiveZoneNameServers,omitempty"`
	// Region is the AWS region the provisioner deployed the node in
	// (provisioner v1.60.0 and later).
	Region string `json:"region,omitempty"`
}

// ComputeNodeErrorEvent represents error events from the provisioner
type ComputeNodeErrorEvent struct {
	Action        string `json:"action"`
	ComputeNodeId string `json:"computeNodeId"`
	Identifier    string `json:"identifier"`
	ErrorMessage  string `json:"errorMessage"`
	ErrorType     string `json:"errorType"`
	Timestamp     string `json:"timestamp"`
	JobId         string `json:"jobId,omitempty"`
}

// ComputeNodeEventBridgeHandler handles EventBridge events from the compute node provisioner
func ComputeNodeEventBridgeHandler(ctx context.Context, event events.CloudWatchEvent) error {
	log.Printf("Received EventBridge event: Source=%s, DetailType=%s", event.Source, event.DetailType)

	// Load AWS configuration
	cfg, err := utils.LoadAWSConfig(ctx)
	if err != nil {
		log.Printf("Error loading AWS config: %v", err)
		return fmt.Errorf("failed to load AWS config: %w", err)
	}

	// Initialize DynamoDB client and store
	dynamoDBClient := dynamodb.NewFromConfig(cfg)
	computeNodesTable := os.Getenv("COMPUTE_NODES_TABLE")
	if computeNodesTable == "" {
		log.Printf("COMPUTE_NODES_TABLE environment variable not set")
		return fmt.Errorf("COMPUTE_NODES_TABLE not configured")
	}

	nodeStore := store_dynamodb.NewNodeDatabaseStore(dynamoDBClient, computeNodesTable)

	// Handle different event types based on DetailType
	switch event.DetailType {
	case "ComputeNodeCREATE":
		return handleProvisioningComplete(ctx, nodeStore, event.Detail)
	case "ComputeNodeCREATEError":
		return handleProvisioningError(ctx, nodeStore, event.Detail)
	case "ComputeNodeUPDATE":
		return handleUpdateComplete(ctx, nodeStore, event.Detail)
	case "ComputeNodeUPDATEError":
		return handleProvisioningError(ctx, nodeStore, event.Detail)
	case "ComputeNodeDELETE":
		return handleDeleteComplete(ctx, nodeStore, event.Detail)
	case "ComputeNodeDELETEError":
		return handleProvisioningError(ctx, nodeStore, event.Detail)
	default:
		log.Printf("Unknown event type: %s", event.DetailType)
		return nil // Don't error on unknown events
	}
}

func handleProvisioningComplete(ctx context.Context, nodeStore store_dynamodb.NodeStore, detail json.RawMessage) error {
	var event ComputeNodeEvent
	if err := json.Unmarshal(detail, &event); err != nil {
		log.Printf("Error unmarshaling CREATE event: %v", err)
		return fmt.Errorf("failed to unmarshal CREATE event: %w", err)
	}

	log.Printf("Processing CREATE completion for node %s", event.ComputeNodeId)

	// Get the existing node from DynamoDB
	node, err := nodeStore.GetById(ctx, event.ComputeNodeId)
	if err != nil {
		log.Printf("Error fetching node %s: %v", event.ComputeNodeId, err)
		return fmt.Errorf("failed to fetch node: %w", err)
	}

	// Check if node exists
	if node.Uuid == "" {
		log.Printf("Node %s not found in database", event.ComputeNodeId)
		return fmt.Errorf("node %s not found", event.ComputeNodeId)
	}

	if !isCurrentJob(node, event.JobId) {
		log.Printf("Ignoring CREATE completion of job %s: node %s is held by job %s", event.JobId, event.ComputeNodeId, node.ProvisionerJobId)
		return nil
	}

	// Update node with provisioning results
	node.ComputeNodeGatewayUrl = event.ComputeNodeGatewayUrl
	node.EfsId = event.EfsId
	node.QueueUrl = event.QueueUrl
	node.Status = "Enabled" // Change from Pending to Enabled
	// A node that was not built in the region it was created for is not
	// shown as working: it is Failed, with what was built on its record so a
	// delete can remove it.
	if err := checkEventRegion(serviceRegion(), &node, event); err != nil {
		log.Printf("Error: %v; marking the node Failed", err)
		node.Status = "Failed"
	}
	readJobId := node.ProvisionerJobId
	endProvisionerJob(&node)

	// Update the node in DynamoDB (if no job started or ended meanwhile; the
	// event is then retried on the node as it is)
	if err := nodeStore.PutIfJobUnchanged(ctx, node, readJobId); err != nil {
		log.Printf("Error updating node %s: %v", event.ComputeNodeId, err)
		return fmt.Errorf("failed to update node: %w", err)
	}

	log.Printf("Successfully updated node %s to %s status with infrastructure details", event.ComputeNodeId, node.Status)

	// Best-effort: create/refresh the interactive subdomain NS delegation, and —
	// if this is the FIRST time the zone is delegated — kick off phase 2 (cert
	// validation + HTTPS listener), which the provisioner deliberately skipped on
	// the first pass to avoid deadlocking on an undelegated zone.
	ensureInteractiveDelegation(ctx, nodeStore, event)
	return nil
}

// ensureInteractiveDelegation upserts the NS delegation for the node's
// interactive-session subdomain in the Pennsieve parent zone, then — only when
// the delegation was NEWLY created — auto-triggers a phase-2 re-provision so the
// HTTPS listener comes up without any operator action. Best-effort: a failure
// here must not fail provisioning (the node is already Enabled). The delegation
// logic lives in interactivedns and is transport-agnostic so a future non-AWS
// (e.g. Azure) provisioner can reuse it via a different channel.
func ensureInteractiveDelegation(ctx context.Context, nodeStore store_dynamodb.NodeStore, event ComputeNodeEvent) {
	if event.InteractiveZoneName == "" || len(event.InteractiveZoneNameServers) == 0 {
		return
	}
	parentZoneID := os.Getenv("INTERACTIVE_PARENT_ZONE_ID")
	if parentZoneID == "" {
		log.Printf("INTERACTIVE_PARENT_ZONE_ID not set; skipping NS delegation for %s", event.InteractiveZoneName)
		return
	}
	cfg, err := utils.LoadAWSConfig(ctx)
	if err != nil {
		log.Printf("Warning: failed to load AWS config for NS delegation: %v", err)
		return
	}
	r53 := route53.NewFromConfig(cfg)
	created, err := interactivedns.EnsureZoneDelegation(ctx, r53, parentZoneID, event.InteractiveZoneName, event.InteractiveZoneNameServers)
	if err != nil {
		log.Printf("Warning: failed to ensure NS delegation for %s: %v", event.InteractiveZoneName, err)
		return
	}
	log.Printf("Ensured interactive NS delegation for %s (%d name servers, newlyCreated=%v)", event.InteractiveZoneName, len(event.InteractiveZoneNameServers), created)

	// Loop-safe: only on first delegation. Phase 2 is itself an UPDATE → its
	// event re-runs this, but by then the NS record exists → created=false → no
	// re-trigger.
	if created {
		triggerInteractivePhase2(ctx, cfg, nodeStore, event.ComputeNodeId)
	}
}

func handleProvisioningError(ctx context.Context, nodeStore store_dynamodb.NodeStore, detail json.RawMessage) error {
	var event ComputeNodeErrorEvent
	if err := json.Unmarshal(detail, &event); err != nil {
		log.Printf("Error unmarshaling error event: %v", err)
		return fmt.Errorf("failed to unmarshal error event: %w", err)
	}

	log.Printf("Processing provisioning error for node %s: %s", event.ComputeNodeId, event.ErrorMessage)

	node, err := nodeStore.GetById(ctx, event.ComputeNodeId)
	if err != nil {
		log.Printf("Error fetching node %s: %v", event.ComputeNodeId, err)
		return fmt.Errorf("failed to fetch node: %w", err)
	}
	if node.Uuid == "" {
		log.Printf("Node %s not found in database", event.ComputeNodeId)
		return nil
	}
	if !isCurrentJob(node, event.JobId) {
		log.Printf("Ignoring %s error of job %s: node %s is held by job %s", event.Action, event.JobId, event.ComputeNodeId, node.ProvisionerJobId)
		return nil
	}

	// Update node status to Failed, ending its job. A failed update leaves
	// the node on the version it was running.
	node.Status = "Failed"
	node.PendingProvisionerImage = ""
	node.PendingProvisionerImageTag = ""
	readJobId := node.ProvisionerJobId
	endProvisionerJob(&node)
	if err := nodeStore.PutIfJobUnchanged(ctx, node, readJobId); err != nil {
		log.Printf("Error updating node %s status to Failed: %v", event.ComputeNodeId, err)
		return fmt.Errorf("failed to update node status: %w", err)
	}

	// Optionally, store error details in a separate field or log
	// You might want to extend the DynamoDB schema to include error information

	log.Printf("Updated node %s to Failed status due to: %s", event.ComputeNodeId, event.ErrorMessage)
	return nil
}

func handleUpdateComplete(ctx context.Context, nodeStore store_dynamodb.NodeStore, detail json.RawMessage) error {
	var event ComputeNodeEvent
	if err := json.Unmarshal(detail, &event); err != nil {
		log.Printf("Error unmarshaling UPDATE event: %v", err)
		return fmt.Errorf("failed to unmarshal UPDATE event: %w", err)
	}

	log.Printf("Processing UPDATE completion for node %s", event.ComputeNodeId)

	// Get the existing node
	node, err := nodeStore.GetById(ctx, event.ComputeNodeId)
	if err != nil {
		log.Printf("Error fetching node %s: %v", event.ComputeNodeId, err)
		return fmt.Errorf("failed to fetch node: %w", err)
	}

	if node.Uuid == "" {
		log.Printf("Node %s not found in database", event.ComputeNodeId)
		return fmt.Errorf("node %s not found", event.ComputeNodeId)
	}

	if !isCurrentJob(node, event.JobId) {
		log.Printf("Ignoring UPDATE completion of job %s: node %s is held by job %s", event.JobId, event.ComputeNodeId, node.ProvisionerJobId)
		return nil
	}

	// Update infrastructure details if provided
	regionErr := checkEventRegion(serviceRegion(), &node, event)
	if event.ComputeNodeGatewayUrl != "" {
		node.ComputeNodeGatewayUrl = event.ComputeNodeGatewayUrl
	}
	if event.EfsId != "" {
		node.EfsId = event.EfsId
	}
	if event.QueueUrl != "" {
		node.QueueUrl = event.QueueUrl
	}

	// Update the workflow manager tag if provided
	if event.WorkflowManagerTag != "" {
		node.WorkflowManagerTag = event.WorkflowManagerTag
	}

	// The update's version, recorded when it started (PUT), is now running.
	if node.PendingProvisionerImageTag != "" {
		if node.PendingProvisionerImage != "" {
			node.ProvisionerImage = node.PendingProvisionerImage
		}
		node.ProvisionerImageTag = node.PendingProvisionerImageTag
	}
	node.PendingProvisionerImage = ""
	node.PendingProvisionerImageTag = ""

	// Update provisioner image/tag if provided
	if event.ProvisionerImage != "" {
		node.ProvisionerImage = event.ProvisionerImage
	}
	if event.ProvisionerImageTag != "" {
		node.ProvisionerImageTag = event.ProvisionerImageTag
	}

	// Ensure status is Enabled after successful update, unless the node is
	// not in the region it was created for
	node.Status = "Enabled"
	if regionErr != nil {
		log.Printf("Error: %v; marking the node Failed", regionErr)
		node.Status = "Failed"
	}
	readJobId := node.ProvisionerJobId
	endProvisionerJob(&node)

	// Save the updated node (if no job started or ended meanwhile; the event
	// is then retried on the node as it is)
	if err := nodeStore.PutIfJobUnchanged(ctx, node, readJobId); err != nil {
		log.Printf("Error updating node %s: %v", event.ComputeNodeId, err)
		return fmt.Errorf("failed to update node: %w", err)
	}

	log.Printf("Successfully processed UPDATE for node %s", event.ComputeNodeId)

	// Best-effort: refresh the interactive subdomain NS delegation if present.
	// An UPDATE that just enabled interactive (or re-created the shared zone)
	// carries fresh name servers, so re-upserting keeps the delegation current.
	ensureInteractiveDelegation(ctx, nodeStore, event)
	return nil
}

func handleDeleteComplete(ctx context.Context, nodeStore store_dynamodb.NodeStore, detail json.RawMessage) error {
	var event ComputeNodeEvent
	if err := json.Unmarshal(detail, &event); err != nil {
		log.Printf("Error unmarshaling DELETE event: %v", err)
		return fmt.Errorf("failed to unmarshal DELETE event: %w", err)
	}

	log.Printf("Processing DELETE completion for node %s", event.ComputeNodeId)

	// Load AWS configuration for additional cleanup
	cfg, err := utils.LoadAWSConfig(ctx)
	if err != nil {
		log.Printf("Error loading AWS config for cleanup: %v", err)
		return fmt.Errorf("failed to load AWS config: %w", err)
	}

	// The node's records, its access records and, when no interactive node
	// remains, the account's interactive DNS delegation.
	return noderecords.Remove(ctx, cfg, dynamodb.NewFromConfig(cfg), nodeStore, event.ComputeNodeId)
}
