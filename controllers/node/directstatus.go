//nolint:funlen,gocyclo // single-pass boundary logic reads clearest unsplit.
package node

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	clabernetesapisv1alpha1 "github.com/clabernetes/clabernetes/apis/v1alpha1"
	clabernetesconstants "github.com/clabernetes/clabernetes/constants"
	clabernetesinternaldeviceplan "github.com/clabernetes/clabernetes/internal/deviceplan"
	clabernetesinternaldirectpod "github.com/clabernetes/clabernetes/internal/directpod"
	clabernetesinternalocimetadata "github.com/clabernetes/clabernetes/internal/ocimetadata"
	clabernetesutilcontainerlab "github.com/clabernetes/clabernetes/util/containerlab"
	k8sappsv1 "k8s.io/api/apps/v1"
	k8scorev1 "k8s.io/api/core/v1"
	apimachineryerrors "k8s.io/apimachinery/pkg/api/errors"
	apimachinerymeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	directStoppedReason      = "Stopped"
	directStoppingReason     = "Stopping"
	directRunningReason      = "Running"
	directStoppedMessage     = "the Node is stopped; its workload is scaled to zero"
	directPodPendingReason   = "DirectPodPending"
	directPlanPendingReason  = "PlanPending"
	directPlanPendingMessage = "direct device plan is being reconciled for the current " +
		"desired state"
)

func (r *Reconciler) invalidateStaleDirectStatus(
	ctx context.Context,
	node *clabernetesapisv1alpha1.Node,
) error {
	if node == nil || node.Status.Readiness != clabernetesconstants.NodeStatusReady ||
		!directStatusNeedsReconciliation(node) {
		return nil
	}

	return r.markDirectStatusPending(ctx, node)
}

func (r *Reconciler) invalidateStaleDirectStatuses(
	ctx context.Context,
	groupMembers []string,
	nodesByName map[string]*clabernetesapisv1alpha1.Node,
) error {
	stale := false

	for _, memberName := range groupMembers {
		member := nodesByName[memberName]
		if member != nil && directStatusNeedsReconciliation(member) {
			stale = true

			break
		}
	}

	if !stale {
		return nil
	}

	return r.markDirectGroupStatusesPending(ctx, groupMembers, nodesByName)
}

// markDirectStatusesPendingForNodes invalidates groups affected by an external object event.
// Unlike generation-based invalidation, this is intentionally unconditional for ready members:
// the event may change the rendered workload without changing any Node generation.
func (r *Reconciler) markDirectStatusesPendingForNodes(
	ctx context.Context,
	namespace string,
	nodeNames []string,
) error {
	if len(nodeNames) == 0 {
		return nil
	}

	reader := ctrlruntimeclient.Reader(r.Client)
	if r.apiReader != nil {
		reader = r.apiReader
	}

	nodes := &clabernetesapisv1alpha1.NodeList{}
	if err := reader.List(ctx, nodes, ctrlruntimeclient.InNamespace(namespace)); err != nil {
		return fmt.Errorf("listing Nodes for direct status invalidation: %w", err)
	}

	nodesByName := clabernetesutilcontainerlab.NodesByName(nodes.Items)
	primaryNames := make(map[string]struct{}, len(nodeNames))
	for _, nodeName := range nodeNames {
		primaryName := clabernetesutilcontainerlab.ResolvePrimaryNode(nodesByName, nodeName)
		primaryNames[primaryName] = struct{}{}
	}

	for primaryName := range primaryNames {
		groupMembers := clabernetesutilcontainerlab.ResolveGroupMembers(nodesByName, primaryName)
		if err := r.markDirectGroupStatusesPending(ctx, groupMembers, nodesByName); err != nil {
			return err
		}
	}

	return nil
}

func (r *Reconciler) markDirectGroupStatusesPending(
	ctx context.Context,
	groupMembers []string,
	nodesByName map[string]*clabernetesapisv1alpha1.Node,
) error {
	for _, memberName := range groupMembers {
		member := nodesByName[memberName]
		if member == nil || member.Status.Readiness != clabernetesconstants.NodeStatusReady {
			continue
		}

		if err := r.markDirectStatusPending(ctx, member); err != nil {
			return err
		}
	}

	return nil
}

func directStatusNeedsReconciliation(node *clabernetesapisv1alpha1.Node) bool {
	if node == nil {
		return false
	}

	planApplied := apimachinerymeta.FindStatusCondition(
		node.Status.Conditions,
		clabernetesapisv1alpha1.NodeConditionPlanApplied,
	)

	return planApplied == nil ||
		planApplied.Status != metav1.ConditionTrue ||
		planApplied.ObservedGeneration != node.GetGeneration()
}

func (r *Reconciler) markDirectStatusPending(
	ctx context.Context,
	node *clabernetesapisv1alpha1.Node,
) error {
	previousConditions := slices.Clone(node.Status.Conditions)
	desiredStatus := *node.Status.DeepCopy()
	setDirectStatusPending(&desiredStatus, node, directPlanPendingReason, directPlanPendingMessage)

	if err := r.updateNodeStatus(ctx, node, desiredStatus); err != nil {
		return fmt.Errorf("marking direct status pending: %w", err)
	}

	r.recordDirectConditionTransitions(
		node,
		previousConditions,
		desiredStatus.Conditions,
		desiredStatus.PlanDigest,
	)

	return nil
}

func setDirectStatusPending(
	desiredStatus *clabernetesapisv1alpha1.NodeStatus,
	node *clabernetesapisv1alpha1.Node,
	reason,
	message string,
) {
	desiredStatus.Readiness = clabernetesconstants.NodeStatusNotReady

	setDirectStatusCondition(
		desiredStatus,
		node,
		clabernetesapisv1alpha1.NodeConditionPlanApplied,
		metav1.ConditionFalse,
		reason,
		message,
	)

	for _, conditionType := range []string{
		clabernetesapisv1alpha1.NodeConditionPrepared,
		clabernetesapisv1alpha1.NodeConditionConnectivityReady,
		clabernetesapisv1alpha1.NodeConditionContainersReady,
	} {
		setDirectStatusCondition(
			desiredStatus,
			node,
			conditionType,
			metav1.ConditionUnknown,
			reason,
			message,
		)
	}

	apimachinerymeta.RemoveStatusCondition(
		&desiredStatus.Conditions,
		clabernetesapisv1alpha1.NodeConditionLinkLifecycleAction,
	)
}

func (r *Reconciler) reportDirectPreflightFailure(
	ctx context.Context,
	node *clabernetesapisv1alpha1.Node,
	err error,
) error {
	diagnostic := classifyDirectPreflightFailure(err)
	if !diagnostic.report {
		return nil
	}

	previousConditions := slices.Clone(node.Status.Conditions)
	desiredStatus := *node.Status.DeepCopy()
	desiredStatus.Readiness = clabernetesconstants.NodeStatusNotReady
	setDirectStatusCondition(
		&desiredStatus,
		node,
		clabernetesapisv1alpha1.NodeConditionPlanApplied,
		metav1.ConditionFalse,
		diagnostic.reason,
		diagnostic.message+diagnostic.note,
	)

	if updateErr := r.updateNodeStatus(ctx, node, desiredStatus); updateErr != nil {
		return fmt.Errorf("reporting direct preflight failure: %w", updateErr)
	}

	r.recordDirectConditionTransitions(
		node,
		previousConditions,
		desiredStatus.Conditions,
		desiredStatus.PlanDigest,
	)

	return nil
}

// directPreflightDiagnostic is the one place that classifies a failed reconcile into a status
// reason and the operator-facing message that goes with it, so the reason, the cause, and the
// note about what the failed pass left on the cluster cannot drift apart.
type directPreflightDiagnostic struct {
	reason  string
	message string
	// note states what the failed pass left on the cluster; it is appended to the message when
	// the condition is written.
	note   string
	report bool
}

const (
	// directWorkloadUntouched is the note for every failure that precedes the Deployment apply:
	// the last successfully applied workload is still the one running.
	directWorkloadUntouched = "; the last successfully applied device workload was left unchanged"
	// directServicesPending is the note for a failure after the Deployment apply. It claims only
	// that the Deployment was applied, never that its Pod template changed: a retried pass whose
	// Deployment already conformed writes nothing and still reaches the Service applies.
	directServicesPending = "; the device Deployment was already applied, only its Services " +
		"could not be applied"
)

func directApplyDiagnostic(applyErr *applyError) directPreflightDiagnostic {
	// An object the API server rejects as invalid is terminal until the spec changes; anything
	// else (an exhausted NodePort range, a timeout, a conflict) is retried and may clear on its
	// own, but must still be visible while it persists.
	suffix := "ApplyFailed"
	if apimachineryerrors.IsInvalid(applyErr.cause) ||
		apimachineryerrors.IsBadRequest(applyErr.cause) {
		suffix = "Invalid"
	}

	// reconcileDirect applies the device Deployment before the per-Node Services, so a Service
	// failure reports the Deployment as applied. Every other object is applied before it.
	note := directWorkloadUntouched
	if applyErr.kind == applyKindService {
		note = directServicesPending
	}

	return directPreflightDiagnostic{
		reason: applyErr.kind + suffix, message: applyErr.Error(), note: note, report: true,
	}
}

func classifyDirectPreflightFailure(err error) directPreflightDiagnostic {
	if planningErr, ok := errors.AsType[*clabernetesinternaldeviceplan.Error](err); ok {
		return directPreflightDiagnostic{
			reason: "Plan" + string(planningErr.Code), message: planningErr.Error(),
			note: directWorkloadUntouched, report: true,
		}
	}

	if metadataErr, ok := errors.AsType[*clabernetesinternalocimetadata.Error](err); ok {
		return directPreflightDiagnostic{
			reason: "OCIMetadata" + string(metadataErr.Code), message: metadataErr.Error(),
			note: directWorkloadUntouched, report: true,
		}
	}

	if pullSecretErr, ok := errors.AsType[*imagePullSecretError](err); ok {
		// A referenced pull Secret the resolver cannot read blocks planning exactly like bad
		// registry credentials do; without a condition the Node would sit with an empty status
		// while the reconciler retries invisibly.
		reason := "ImagePullSecretUnreadable"
		if apimachineryerrors.IsNotFound(pullSecretErr.cause) {
			reason = "ImagePullSecretMissing"
		}

		return directPreflightDiagnostic{
			reason: reason, message: pullSecretErr.Error(), note: directWorkloadUntouched,
			report: true,
		}
	}

	if errors.Is(err, ErrInvalidPlanArtifact) || errors.Is(err, ErrInvalidPlannerInput) {
		// The controller refused to publish a generated artifact (malformed, oversized, or
		// carrying a sensitive value). The refusal repeats identically on every reconcile, so
		// without a condition the Node keeps its last status while only the manager log shows
		// why the workload never rolls.
		return directPreflightDiagnostic{
			reason: "PlanRejected", message: err.Error(), note: directWorkloadUntouched,
			report: true,
		}
	}

	if errors.Is(err, ErrPlanArtifactConflict) || errors.Is(err, ErrPlannerInputConflict) ||
		errors.Is(err, ErrWorkerOutputConflict) {
		// A foreign object occupies the content-addressed name of an immutable artifact;
		// planning cannot progress until that object is removed.
		return directPreflightDiagnostic{
			reason: "PlanArtifactConflict", message: err.Error(), note: directWorkloadUntouched,
			report: true,
		}
	}

	if applyErr, ok := errors.AsType[*applyError](err); ok {
		return directApplyDiagnostic(applyErr)
	}

	return directPreflightDiagnostic{}
}

//nolint:gocognit // one status-projection pass over every plan family.
func (r *Reconciler) updateDirectStatuses(
	ctx context.Context,
	primary *clabernetesapisv1alpha1.Node,
	plan clabernetesinternaldeviceplan.Plan,
	deployment *k8sappsv1.Deployment,
	groupMembers []string,
	nodesByName map[string]*clabernetesapisv1alpha1.Node,
	exposedPorts map[string]*clabernetesapisv1alpha1.NodeExposedPorts,
	profile *ResolvedProfile,
	linkLifecycleMode clabernetesinternaldeviceplan.LinkApplyMode,
) error {
	planDigest, err := plan.Digest()
	if err != nil {
		return err
	}

	pod, err := r.currentDirectPod(ctx, primary, deployment)
	if err != nil {
		return err
	}

	preparedStatus, preparedReason, preparedMessage := directHelperCondition(
		pod,
		clabernetesinternaldirectpod.PreparationContainerName,
		true,
	)
	connectivityStatus, connectivityReason, connectivityMessage := directHelperCondition(
		pod,
		clabernetesinternaldirectpod.ConnectivityContainerName,
		false,
	)

	runState, err := r.observeDirectRunState(ctx, primary, deployment, pod)
	if err != nil {
		return err
	}
	if runState.parked {
		preparedStatus, preparedReason, preparedMessage = metav1.ConditionUnknown,
			directStoppedReason, directStoppedMessage
		connectivityStatus, connectivityReason, connectivityMessage = metav1.ConditionUnknown,
			directStoppedReason, directStoppedMessage
	}

	containerPlans := make(map[string]clabernetesinternaldeviceplan.ContainerPlan,
		len(plan.Containers))
	for _, container := range plan.Containers {
		containerPlans[container.ID] = container
	}

	containerStatuses := map[string]k8scorev1.ContainerStatus{}
	containerSpecImages := map[string]string{}

	if pod != nil {
		for _, status := range pod.Status.ContainerStatuses {
			containerStatuses[status.Name] = status
		}

		for _, container := range pod.Spec.Containers {
			containerSpecImages[container.Name] = container.Image
		}
	}

	plansByNodeID := make(map[string]clabernetesinternaldeviceplan.NodePlan, len(plan.Nodes))
	for _, logicalNode := range plan.Nodes {
		plansByNodeID[logicalNode.ID] = logicalNode
	}

	managementByNodeID := directManagementPlansByNodeID(plan)

	for _, memberName := range groupMembers {
		member := nodesByName[memberName]
		if member == nil {
			continue
		}

		logicalNode, exists := plansByNodeID[string(member.GetUID())]
		if !exists || logicalNode.Name != member.GetName() {
			return planInputError(
				clabernetesinternaldeviceplan.ErrorInvariant,
				"nodePlan.nodes",
				"applied plan does not identify every workload Node by UID and name",
			)
		}

		observations, applicationsReady, readinessMessage, observeErr := observeDirectContainers(
			logicalNode,
			containerPlans,
			containerStatuses,
			containerSpecImages,
			pod != nil,
		)
		if observeErr != nil {
			return observeErr
		}

		containersStatus := metav1.ConditionUnknown
		containersReason := directPodPendingReason

		if runState.parked {
			containersReason = directStoppedReason
			readinessMessage = directStoppedMessage
		}

		if pod != nil {
			containersStatus = metav1.ConditionFalse
			containersReason = "DirectContainersNotReady"

			if applicationsReady {
				containersStatus = metav1.ConditionTrue
				containersReason = "ContainersReady"
				readinessMessage = "all required direct application containers are ready"
			}
		}

		previousConditions := slices.Clone(member.Status.Conditions)
		desiredStatus := member.DeepCopy().Status

		desiredStatus.Readiness = clabernetesconstants.NodeStatusUnknown
		if preparedStatus == metav1.ConditionTrue &&
			connectivityStatus == metav1.ConditionTrue &&
			containersStatus == metav1.ConditionTrue {
			desiredStatus.Readiness = clabernetesconstants.NodeStatusReady
		} else if preparedStatus == metav1.ConditionFalse ||
			connectivityStatus == metav1.ConditionFalse ||
			containersStatus == metav1.ConditionFalse {
			desiredStatus.Readiness = clabernetesconstants.NodeStatusNotReady
		}

		desiredStatus.ExposedPorts = exposedPorts[memberName]
		desiredStatus.AppliedProfile = copyAppliedProfile(
			profile.AppliedProfile,
		)
		desiredStatus.PlanDigest = planDigest
		desiredStatus.DirectContainers = observations
		desiredStatus.DirectManagement = directManagementStatus(
			managementByNodeID[string(member.GetUID())],
		)
		setDirectStatusCondition(
			&desiredStatus,
			member,
			clabernetesapisv1alpha1.NodeConditionPlanApplied,
			metav1.ConditionTrue,
			"PlanApplied",
			"status is bound to the current planner-verified direct device plan",
		)

		statusLifecycleMode := linkLifecycleMode
		if statusLifecycleMode == "" {
			statusLifecycleMode = directDeploymentLinkLifecycleMode(deployment, planDigest)
		}

		setDirectLinkLifecycleActionCondition(
			&desiredStatus,
			member,
			statusLifecycleMode,
			planDigest,
		)
		setDirectStatusCondition(
			&desiredStatus,
			member,
			clabernetesapisv1alpha1.NodeConditionPrepared,
			preparedStatus,
			preparedReason,
			preparedMessage,
		)
		setDirectStatusCondition(
			&desiredStatus,
			member,
			clabernetesapisv1alpha1.NodeConditionConnectivityReady,
			connectivityStatus,
			connectivityReason,
			connectivityMessage,
		)
		setDirectStatusCondition(
			&desiredStatus,
			member,
			clabernetesapisv1alpha1.NodeConditionContainersReady,
			containersStatus,
			containersReason,
			readinessMessage,
		)
		setDirectStatusCondition(
			&desiredStatus,
			member,
			clabernetesapisv1alpha1.NodeConditionProfileResolved,
			metav1.ConditionTrue,
			"NodeProfileResolved",
			nodeProfileResolutionMessage(desiredStatus.AppliedProfile),
		)
		setDirectDeviceStateResetCondition(&desiredStatus, member, deployment, preparedStatus)
		runState.apply(&desiredStatus, member, primary)

		if err = r.updateNodeStatus(ctx, member, desiredStatus); err != nil {
			return fmt.Errorf("updating direct status for Node %s: %w", memberName, err)
		}

		r.recordDirectConditionTransitions(
			member,
			previousConditions,
			desiredStatus.Conditions,
			planDigest,
		)
	}

	return nil
}

func directDeploymentLinkLifecycleMode(
	deployment *k8sappsv1.Deployment,
	planDigest string,
) clabernetesinternaldeviceplan.LinkApplyMode {
	if deployment == nil ||
		deployment.Spec.Template.
			Annotations[clabernetesinternaldirectpod.LinkLifecyclePlanDigestAnnotation] !=
			planDigest {
		return ""
	}

	mode := clabernetesinternaldeviceplan.LinkApplyMode(
		deployment.Spec.Template.
			Annotations[clabernetesinternaldirectpod.LinkLifecycleModeAnnotation],
	)
	if mode != clabernetesinternaldeviceplan.LinkApplyRestart &&
		mode != clabernetesinternaldeviceplan.LinkApplyRecreate {
		return ""
	}

	return mode
}

func setDirectLinkLifecycleActionCondition(
	status *clabernetesapisv1alpha1.NodeStatus,
	node *clabernetesapisv1alpha1.Node,
	mode clabernetesinternaldeviceplan.LinkApplyMode,
	planDigest string,
) {
	if mode != clabernetesinternaldeviceplan.LinkApplyLive &&
		mode != clabernetesinternaldeviceplan.LinkApplyRestart &&
		mode != clabernetesinternaldeviceplan.LinkApplyRecreate {
		apimachinerymeta.RemoveStatusCondition(
			&status.Conditions,
			clabernetesapisv1alpha1.NodeConditionLinkLifecycleAction,
		)

		return
	}

	setDirectStatusCondition(
		status,
		node,
		clabernetesapisv1alpha1.NodeConditionLinkLifecycleAction,
		metav1.ConditionTrue,
		"Link"+string(mode),
		fmt.Sprintf(
			"%s Link lifecycle action selected for direct plan %s; "+
				"ConnectivityReady and ContainersReady report convergence",
			mode,
			planDigest,
		),
	)
}

func directManagementPlansByNodeID(
	plan clabernetesinternaldeviceplan.Plan,
) map[string]clabernetesinternaldeviceplan.ManagementPlan {
	managementByNodeID := make(
		map[string]clabernetesinternaldeviceplan.ManagementPlan,
		len(plan.Management),
	)
	for _, management := range plan.Management {
		managementByNodeID[management.NodeID] = management
	}

	return managementByNodeID
}

func directManagementStatus(
	management clabernetesinternaldeviceplan.ManagementPlan,
) *clabernetesapisv1alpha1.NodeDirectManagementStatus {
	if management.ID == "" {
		return nil
	}

	return &clabernetesapisv1alpha1.NodeDirectManagementStatus{
		InterfaceName: management.InterfaceName,
		IPv4:          management.IPv4,
		IPv4Gateway:   management.IPv4Gateway,
		IPv6:          management.IPv6,
		IPv6Gateway:   management.IPv6Gateway,
	}
}

func (r *Reconciler) currentDirectPod(
	ctx context.Context,
	node *clabernetesapisv1alpha1.Node,
	deployment *k8sappsv1.Deployment,
) (*k8scorev1.Pod, error) {
	if deployment == nil {
		return nil, nil //nolint:nilnil // no workload means no pod to observe.
	}

	pods := &k8scorev1.PodList{}
	if err := r.Client.List(
		ctx,
		pods,
		ctrlruntimeclient.InNamespace(node.GetNamespace()),
		ctrlruntimeclient.MatchingLabels(deployment.Spec.Selector.MatchLabels),
	); err != nil {
		return nil, fmt.Errorf("listing direct device Pods: %w", err)
	}

	candidates := make([]*k8scorev1.Pod, 0, len(pods.Items))

	coldPlanDigest := deployment.Spec.Template.
		Annotations[clabernetesinternaldirectpod.PlanDigestAnnotation]
	if coldPlanDigest == "" {
		return nil, nil //nolint:nilnil // an absent observation is valid.
	}

	for index := range pods.Items {
		pod := &pods.Items[index]
		if pod.GetDeletionTimestamp() != nil ||
			pod.GetAnnotations()[clabernetesinternaldirectpod.PlanDigestAnnotation] !=
				coldPlanDigest ||
			pod.GetAnnotations()[clabernetesinternaldirectpod.NodeUIDAnnotation] !=
				string(node.GetUID()) {
			continue
		}

		candidates = append(candidates, pod)
	}

	if len(candidates) == 0 {
		return nil, nil //nolint:nilnil // an absent observation is valid.
	}

	slices.SortFunc(candidates, func(left, right *k8scorev1.Pod) int {
		return right.GetCreationTimestamp().Time.Compare(left.GetCreationTimestamp().Time)
	})

	return candidates[0], nil
}

func observeDirectContainers(
	node clabernetesinternaldeviceplan.NodePlan,
	containerPlans map[string]clabernetesinternaldeviceplan.ContainerPlan,
	statuses map[string]k8scorev1.ContainerStatus,
	specImages map[string]string,
	podExists bool,
) ([]clabernetesapisv1alpha1.NodeDirectContainerStatus, bool, string, error) {
	observations := make(
		[]clabernetesapisv1alpha1.NodeDirectContainerStatus,
		0,
		len(node.ContainerIDs),
	)
	ready := podExists
	message := "direct device Pod has not been created for the current plan"

	readinessIDs := make(map[string]bool, len(node.ReadinessContainerIDs))
	for _, id := range node.ReadinessContainerIDs {
		readinessIDs[id] = true
	}

	for _, id := range node.ContainerIDs {
		planned, exists := containerPlans[id]
		if !exists || planned.NodeID != node.ID {
			return nil, false, "", planInputError(
				clabernetesinternaldeviceplan.ErrorInvariant,
				"nodePlan.containers",
				"logical Node references an unknown application container",
			)
		}

		name := clabernetesinternaldirectpod.ApplicationContainerName(id)
		status, observed := statuses[name]

		observation := clabernetesapisv1alpha1.NodeDirectContainerStatus{
			ID: id, Name: name, ComponentID: planned.ComponentID, State: "unknown",
		}
		if observed {
			observation.State = directContainerState(status.State)
			observation.Ready = status.Ready
			observation.RestartCount = status.RestartCount
			observation.ImageID = status.ImageID
		}

		if readinessIDs[id] {
			if !observed || status.State.Running == nil || !status.Ready {
				ready = false
				message = directContainerFailureMessage(planned, name, "is not ready")
			}

			specPinned := planned.ImageDigest != "" &&
				strings.Contains(specImages[name], planned.ImageDigest)
			if known, matches := directImageDigestMatches(planned.ImageDigest,
				status.ImageID); !specPinned && known && !matches {
				// The runtime-reported identity only decides when the Pod spec itself is not
				// digest-pinned: a pinned reference is content-addressed by the runtime, and
				// containerd may report the OCI index digest for content cached via a tag pull.
				ready = false
				message = directContainerFailureMessage(
					planned,
					name,
					"kubelet image identity differs from the accepted device plan",
				)
			}
		}

		observations = append(observations, observation)
	}

	slices.SortFunc(
		observations,
		func(left, right clabernetesapisv1alpha1.NodeDirectContainerStatus) int {
			return strings.Compare(left.ID, right.ID)
		},
	)

	return observations, ready, message, nil
}

func directContainerFailureMessage(
	planned clabernetesinternaldeviceplan.ContainerPlan,
	name,
	detail string,
) string {
	if planned.ComponentID != "" {
		return fmt.Sprintf(
			"direct component %q (container %q) %s",
			planned.ComponentID,
			name,
			detail,
		)
	}

	return fmt.Sprintf("direct application container %q %s", name, detail)
}

func directHelperCondition(
	pod *k8scorev1.Pod,
	name string,
	oneShot bool,
) (metav1.ConditionStatus, string, string) {
	if pod == nil {
		return metav1.ConditionUnknown,
			directPodPendingReason,
			"direct device Pod has not been created for the current plan"
	}

	for _, status := range pod.Status.InitContainerStatuses {
		if status.Name != name {
			continue
		}

		if oneShot && status.State.Terminated != nil && status.State.Terminated.ExitCode == 0 {
			return metav1.ConditionTrue, "PreparationCompleted", "direct preparation completed"
		}

		if !oneShot && status.State.Running != nil && status.Ready {
			return metav1.ConditionTrue, "ConnectivityReady", "direct connectivity is ready"
		}

		return metav1.ConditionFalse, "HelperNotReady", "required direct helper is not ready"
	}

	return metav1.ConditionUnknown,
		"HelperPending",
		"required direct helper has no container status"
}

func directContainerState(state k8scorev1.ContainerState) string {
	switch {
	case state.Running != nil:
		return "running"
	case state.Waiting != nil:
		return "waiting"
	case state.Terminated != nil:
		return "terminated"
	default:
		return "unknown"
	}
}

func directImageDigestMatches(expected, imageID string) (bool, bool) {
	expectedDigest, expectedKnown := directSHA256Digest(expected)

	observedDigest, observedKnown := directSHA256Digest(imageID)
	if !expectedKnown || !observedKnown {
		return false, false
	}

	return true, observedDigest == expectedDigest
}

func directSHA256Digest(value string) (string, bool) {
	index := strings.LastIndex(value, "sha256:")
	if index < 0 {
		return "", false
	}

	digest := value[index:]
	if len(digest) != len("sha256:")+64 {
		return "", false
	}

	if _, err := hex.DecodeString(strings.TrimPrefix(digest, "sha256:")); err != nil {
		return "", false
	}

	return strings.ToLower(digest), true
}

func setDirectStatusCondition(
	status *clabernetesapisv1alpha1.NodeStatus,
	node *clabernetesapisv1alpha1.Node,
	conditionType string,
	conditionStatus metav1.ConditionStatus,
	reason,
	message string,
) {
	apimachinerymeta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type: conditionType, Status: conditionStatus, ObservedGeneration: node.GetGeneration(),
		Reason: reason, Message: message,
	})
}

// directRunState is the observed operational state of one shared direct workload.
type directRunState struct {
	// stopped mirrors the primary's runState, which governs the whole shared workload.
	stopped bool
	// workloadStopped is true once a stopped workload has no Pod left.
	workloadStopped bool
	// parked is true when a stopped workload has no current Pod to observe.
	parked bool
	// podRestartTokens holds the restart tokens of the observed Pod; nil without a Pod.
	podRestartTokens map[string]string
}

func (r *Reconciler) observeDirectRunState(
	ctx context.Context,
	primary *clabernetesapisv1alpha1.Node,
	deployment *k8sappsv1.Deployment,
	pod *k8scorev1.Pod,
) (directRunState, error) {
	state := directRunState{stopped: primary.Spec.IsStopped()}
	if state.stopped {
		workloadStopped, err := r.directWorkloadStopped(ctx, primary, deployment)
		if err != nil {
			return state, err
		}

		state.workloadStopped = workloadStopped
		state.parked = pod == nil
	}

	if pod != nil {
		state.podRestartTokens = clabernetesinternaldirectpod.DecodeNodeTokens(
			pod.GetAnnotations()[clabernetesinternaldirectpod.RestartTokensAnnotation],
		)
	}

	return state, nil
}

// apply projects the run state onto one member's desired status.
func (s directRunState) apply(
	desiredStatus *clabernetesapisv1alpha1.NodeStatus,
	member *clabernetesapisv1alpha1.Node,
	primary *clabernetesapisv1alpha1.Node,
) {
	if s.stopped {
		// A stopped Node is deliberately not ready, even while its Pod still terminates.
		desiredStatus.Readiness = clabernetesconstants.NodeStatusNotReady
	}

	if s.podRestartTokens != nil {
		// Without a Pod the last observed token stays: no other Pod could have handled one.
		desiredStatus.ObservedRestartToken = s.podRestartTokens[string(member.GetUID())]
	}

	setDirectStoppedCondition(desiredStatus, member, primary, s.stopped, s.workloadStopped)
}

// directWorkloadStopped reports whether a stopped primary's workload is fully scaled down: the
// Deployment requests zero replicas and no Pod of it remains, terminating Pods included, so a
// client waiting for Stopped=True knows the device processes are gone.
func (r *Reconciler) directWorkloadStopped(
	ctx context.Context,
	primary *clabernetesapisv1alpha1.Node,
	deployment *k8sappsv1.Deployment,
) (bool, error) {
	if deployment == nil {
		return true, nil
	}

	if deployment.Spec.Replicas == nil || *deployment.Spec.Replicas != 0 {
		return false, nil
	}

	pods := &k8scorev1.PodList{}
	if err := r.Client.List(
		ctx,
		pods,
		ctrlruntimeclient.InNamespace(primary.GetNamespace()),
		ctrlruntimeclient.MatchingLabels(deployment.Spec.Selector.MatchLabels),
	); err != nil {
		return false, fmt.Errorf("listing direct device Pods: %w", err)
	}

	return len(pods.Items) == 0, nil
}

// setDirectStoppedCondition reports the operational run state of the workload realizing the
// Node. Grouped Nodes report the state of the shared workload, which their primary governs.
func setDirectStoppedCondition(
	desiredStatus *clabernetesapisv1alpha1.NodeStatus,
	node *clabernetesapisv1alpha1.Node,
	primary *clabernetesapisv1alpha1.Node,
	stopped bool,
	workloadStopped bool,
) {
	conditionStatus := metav1.ConditionFalse
	reason := directRunningReason
	message := "runState is Running"

	switch {
	case stopped && workloadStopped:
		conditionStatus = metav1.ConditionTrue
		reason = directStoppedReason
		message = directStoppedMessage
	case stopped:
		reason = directStoppingReason
		message = "runState is Stopped; waiting for the workload Pod to terminate"
	}

	if stopped && node.GetName() != primary.GetName() {
		message = fmt.Sprintf(
			"%s (the shared workload follows primary Node %q)",
			message,
			primary.GetName(),
		)
	}

	setDirectStatusCondition(
		desiredStatus,
		node,
		clabernetesapisv1alpha1.NodeConditionStopped,
		conditionStatus,
		reason,
		message,
	)
}

// setDirectDeviceStateResetCondition reports the device-state reset token projected into the
// direct workload template for this Node. The token is acknowledged once the workload carrying
// it completed preparation, which is when the artifact re-seed actually happened.
func setDirectDeviceStateResetCondition(
	desiredStatus *clabernetesapisv1alpha1.NodeStatus,
	node *clabernetesapisv1alpha1.Node,
	deployment *k8sappsv1.Deployment,
	preparedStatus metav1.ConditionStatus,
) {
	token := ""

	if deployment != nil {
		raw := deployment.Spec.Template.
			Annotations[clabernetesinternaldirectpod.DeviceStateResetsAnnotation]
		if raw != "" {
			tokens := map[string]string{}
			if json.Unmarshal([]byte(raw), &tokens) == nil {
				token = tokens[string(node.GetUID())]
			}
		}
	}

	if token == "" {
		apimachinerymeta.RemoveStatusCondition(
			&desiredStatus.Conditions,
			clabernetesapisv1alpha1.NodeConditionDeviceStateReset,
		)

		return
	}

	conditionStatus := metav1.ConditionFalse
	reason := "DeviceStateResetPending"
	message := fmt.Sprintf("device-state reset %q awaits Pod preparation", token)

	if preparedStatus == metav1.ConditionTrue {
		conditionStatus = metav1.ConditionTrue
		reason = "DeviceStateResetAcknowledged"
		message = fmt.Sprintf("device-state reset %q re-seeded plan-owned artifacts", token)
	}

	setDirectStatusCondition(
		desiredStatus,
		node,
		clabernetesapisv1alpha1.NodeConditionDeviceStateReset,
		conditionStatus,
		reason,
		message,
	)
}

func (r *Reconciler) recordDirectConditionTransitions(
	node *clabernetesapisv1alpha1.Node,
	previous,
	current []metav1.Condition,
	planDigest string,
) {
	if r.EventRecorder == nil {
		return
	}

	for _, condition := range current {
		if !isDirectStatusCondition(condition.Type) {
			continue
		}

		prior := apimachinerymeta.FindStatusCondition(previous, condition.Type)
		if prior != nil && prior.Status == condition.Status && prior.Reason == condition.Reason &&
			prior.Message == condition.Message {
			continue
		}
		// Conditions retain detailed progress. Events retain completion, actionable failures,
		// lifecycle operations and regressions after readiness, rather than every boot step.
		if !reportDirectConditionEvent(condition, prior) {
			continue
		}

		eventType := k8scorev1.EventTypeNormal
		// Stopped=False means running, which is the normal state rather than a failure.
		if condition.Status == metav1.ConditionFalse &&
			condition.Type != clabernetesapisv1alpha1.NodeConditionStopped {
			eventType = k8scorev1.EventTypeWarning
		}

		r.EventRecorder.Eventf(
			node,
			nil,
			eventType,
			condition.Reason,
			"UpdateDirectStatus",
			"Node %q condition %s is %s for direct plan %s: %s",
			node.GetName(),
			condition.Type,
			condition.Status,
			planDigest,
			condition.Message,
		)
	}
}

func reportDirectConditionEvent(condition metav1.Condition, prior *metav1.Condition) bool {
	switch condition.Reason {
	case "NodeProfileResolved",
		"PlanApplied",
		"PreparationCompleted",
		"ConnectivityReady":
		return false
	case directPodPendingReason, "HelperPending", "PlanPending":
		return prior != nil && prior.Status == metav1.ConditionTrue
	case directStoppedReason:
		// One event for the stop itself; the helper conditions it parks are implied.
		return condition.Type == clabernetesapisv1alpha1.NodeConditionStopped
	case directRunningReason:
		// Every Node starts out Running; only a start after a stop is an operation.
		return prior != nil
	default:
		return true
	}
}

func isDirectStatusCondition(conditionType string) bool {
	switch conditionType {
	case clabernetesapisv1alpha1.NodeConditionProfileResolved,
		clabernetesapisv1alpha1.NodeConditionPlanApplied,
		clabernetesapisv1alpha1.NodeConditionPrepared,
		clabernetesapisv1alpha1.NodeConditionConnectivityReady,
		clabernetesapisv1alpha1.NodeConditionContainersReady,
		clabernetesapisv1alpha1.NodeConditionLinkLifecycleAction,
		clabernetesapisv1alpha1.NodeConditionDeviceStateReset,
		clabernetesapisv1alpha1.NodeConditionStopped:
		return true
	default:
		return false
	}
}
