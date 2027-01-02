//nolint:err113,funlen,gocognit,gocyclo,maintidx,mnd,nestif,nlreturn,noinlineerr,wsl_v5 // The staged reconciler fails closed at every identity boundary.
package node

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path"
	"reflect"
	"runtime"
	"slices"
	"strings"

	clabernetesapisv1alpha1 "github.com/clabernetes/clabernetes/apis/v1alpha1"
	clabernetesconstants "github.com/clabernetes/clabernetes/constants"
	claberneteserrors "github.com/clabernetes/clabernetes/errors"
	clabernetesinternaldeviceplan "github.com/clabernetes/clabernetes/internal/deviceplan"
	clabernetesinternaldeviceruntime "github.com/clabernetes/clabernetes/internal/deviceruntime"
	clabernetesinternaldirectpod "github.com/clabernetes/clabernetes/internal/directpod"
	clabernetesinternaldirectruntime "github.com/clabernetes/clabernetes/internal/directruntime"
	clabernetesinternalocimetadata "github.com/clabernetes/clabernetes/internal/ocimetadata"
	clabernetesinternaltelemetry "github.com/clabernetes/clabernetes/internal/telemetry"
	clabernetesutilcontainerlab "github.com/clabernetes/clabernetes/util/containerlab"
	k8sappsv1 "k8s.io/api/apps/v1"
	k8scorev1 "k8s.io/api/core/v1"
	apiquality "k8s.io/apimachinery/pkg/api/equality"
	apimachineryerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func (r *Reconciler) initializeDirectDependencies() {
	cache, err := clabernetesinternalocimetadata.NewCache(
		clabernetesinternalocimetadata.Resolver{},
		clabernetesinternalocimetadata.CacheOptions{},
	)
	r.directInitializationError = err
	r.ImageMetadataResolver = &ImageMetadataResolver{
		Client:   r.apiReader,
		Resolver: cache,
		Platform: clabernetesinternalocimetadata.Platform{
			OS:           runtime.GOOS,
			Architecture: runtime.GOARCH,
		},
	}
	if r.ImageMetadataResolver.Client == nil {
		r.ImageMetadataResolver.Client = r.Client
	}
	r.PlannerReconciler = &PlannerReconciler{Client: r.Client}
	r.DirectCompatibility = func() (clabernetesinternaldeviceplan.Compatibility, error) {
		return clabernetesinternaldeviceplan.LiveCompatibility(nil)
	}
	if r.DirectResolverServers == nil {
		r.DirectResolverServers = managerResolverServers
	}
	r.DirectPlatform = clabernetesinternalocimetadata.Platform{
		OS:           runtime.GOOS,
		Architecture: runtime.GOARCH,
	}
}

// reconcileDirect advances a content-addressed, package-driven planning pipeline. It does not
// create or update a device Deployment until every generic operation has been planned and
// rendered successfully.
func (r *Reconciler) reconcileDirect(
	ctx context.Context,
	node *clabernetesapisv1alpha1.Node,
) error {
	if strings.TrimSpace(r.DirectRuntimeImage) == "" {
		return r.directUnavailable(node, "NODE_RUNTIME_IMAGE is empty")
	}
	if r.directInitializationError != nil || r.ImageMetadataResolver == nil ||
		r.PlannerReconciler == nil ||
		r.CertificateReconciler == nil ||
		r.EntropyReconciler == nil ||
		r.PlanConfigMapReconciler == nil ||
		r.PlanArtifactReconciler == nil ||
		r.ConnectivityRevisionConfigMapReconciler == nil ||
		r.PersistentVolumeClaimReconciler == nil ||
		r.ServiceReconciler == nil || r.namespaceResourcesReconciler == nil ||
		r.DirectCompatibility == nil {
		return r.directUnavailable(node, "direct-runtime dependencies are unavailable")
	}
	if err := r.namespaceResourcesReconciler.ReconcileDirect(
		ctx,
		node.GetNamespace(),
	); err != nil {
		return fmt.Errorf("reconciling direct-runtime namespace identity: %w", err)
	}

	namespaceNodes := &clabernetesapisv1alpha1.NodeList{}
	if err := r.Client.List(
		ctx,
		namespaceNodes,
		ctrlruntimeclient.InNamespace(node.GetNamespace()),
	); err != nil {
		return fmt.Errorf("listing direct-runtime Nodes: %w", err)
	}
	nodesByName := clabernetesutilcontainerlab.NodesByName(namespaceNodes.Items)
	nodesByName[node.GetName()] = node
	primaryName := clabernetesutilcontainerlab.ResolvePrimaryNode(nodesByName, node.GetName())
	groupMembers := clabernetesutilcontainerlab.ResolveGroupMembers(nodesByName, primaryName)
	if err := r.invalidateStaleDirectStatuses(ctx, groupMembers, nodesByName); err != nil {
		return err
	}

	if primaryName != node.GetName() {
		// The primary owns the shared direct workload. Remove only a stale standalone workload
		// from this Node; its per-Node Service and persistence remain independently owned and are
		// reconciled by the primary group.
		return r.reconcileDirectSecondary(ctx, node)
	}
	profile, err := r.resolveDirectProfile(ctx, node, groupMembers, nodesByName)
	if err != nil {
		switch {
		case errors.Is(err, claberneteserrors.ErrInvalidData):
			return r.updateProfileResolutionFailure(
				ctx,
				groupMembers,
				nodesByName,
				"NodeProfileConflict",
				err.Error(),
			)
		case apimachineryerrors.IsNotFound(err):
			return r.updateProfileResolutionFailure(
				ctx,
				groupMembers,
				nodesByName,
				"NodeProfileNotFound",
				err.Error(),
			)
		}

		return err
	}
	if err = validateDirectProfile(profile); err != nil {
		return err
	}
	payloads, err := r.resolveDirectPayloads(ctx, node.GetNamespace(), groupMembers, nodesByName)
	if err != nil {
		return err
	}
	entropyResolution, err := r.EntropyReconciler.Resolve(ctx, node)
	if err != nil {
		return wrapApplyError(node, applyKindSecret, "reconciling entropy Secret", err)
	}

	links := &clabernetesapisv1alpha1.LinkList{}
	if err = r.Client.List(
		ctx,
		links,
		ctrlruntimeclient.InNamespace(node.GetNamespace()),
	); err != nil {
		return fmt.Errorf("listing direct-runtime Links: %w", err)
	}
	compatibility, err := r.DirectCompatibility()
	if err != nil {
		return fmt.Errorf("deriving imported containerlab compatibility: %w", err)
	}
	management, err := compileDirectManagement(
		groupMembers,
		nodesByName,
		profile.Mgmt,
		directManagementInboundPorts(profile),
	)
	if err != nil {
		return err
	}
	// Generated package configuration completes against the controller-resolved resolver set, so
	// preparation stages planned bytes instead of rendering with the Pod's own resolver.
	resolverServers, err := r.resolverServers()
	if err != nil {
		return err
	}
	management = withResolverServers(management, resolverServers)
	if !r.peerDirectoryAsync {
		if err = r.refreshDirectPeerDirectory(
			ctx,
			node.GetNamespace(),
			profile.Mgmt,
		); err != nil {
			return wrapApplyError(node, applyKindConfigMap, "reconciling peer directory", err)
		}
	}
	baseRequest := PlanInputCompileRequest{
		Primary: node, GroupMembers: groupMembers, NodesByName: nodesByName,
		Links: links.Items, Compatibility: compatibility, Payloads: payloads,
		Management: management, EntropyDigest: entropyResolution.Digest,
	}
	declaredInput, err := CompilePlanInput(baseRequest)
	if err != nil {
		return err
	}
	// Definitions never change during one planner session, so the declared text that screens the
	// sensitive-value set is fixed for the whole reconcile.
	declaredText := declaredNodeText(declaredInput)
	metadataResolver := *r.ImageMetadataResolver
	metadataResolver.Platform = r.DirectPlatform
	registryMetadataTrust, err := compileRegistryMetadataTrust(
		r.configManagerGetter().GetRegistryMetadataTrust(),
	)
	if err != nil {
		return err
	}
	registryMetadataMirrors, err := compileRegistryMetadataMirrors(
		r.configManagerGetter().GetRegistryMetadataMirrors(),
	)
	if err != nil {
		return err
	}
	metadataResolver.TrustFor = registryMetadataTrust.ForReference
	metadataResolver.TrustForRegistry = registryMetadataTrust.ForRegistry
	metadataResolver.MirrorFor = registryMetadataMirrors.ForReference
	declaredDiscovery, err := clabernetesinternaldeviceplan.DiscoverDeclaredImages(
		declaredInput,
		clabernetesconstants.Version,
	)
	if err != nil {
		return err
	}
	declaredMetadata, err := metadataResolver.Resolve(
		ctx,
		node.GetNamespace(),
		*declaredDiscovery,
		profile.PullSecrets,
	)
	if err != nil {
		return err
	}
	sensitiveValues := screenSensitiveValues(
		declaredText,
		declaredMetadata.SensitiveValues,
		entropyResolution.SensitiveValues,
	)
	imagePullSecrets := declaredMetadata.PullSecrets
	keepWorkerArtifacts := map[string]bool{}
	baseRequest.Images = seedImageInputs(declaredMetadata.Images)
	planInput, err := CompilePlanInput(baseRequest)
	if err != nil {
		return err
	}
	planningResult, err := r.PlannerReconciler.Reconcile(ctx, PlannerAttempt{
		Node: node, Input: planInput, SensitiveValues: sensitiveValues,
		Image: r.DirectRuntimeImage, PlannerRevision: clabernetesconstants.Version,
		ImagePullSecrets: imagePullSecrets, EntropySecretName: entropyResolution.SecretName,
	})
	if err != nil {
		return err
	}
	if planningResult.State != PlannerStateSucceeded {
		keepPendingWorkerAttempt(
			keepWorkerArtifacts,
			planningResult.PodName,
			planningResult.InputConfigMapName,
		)

		return nil
	}
	keepConvergedWorkerAttempt(
		keepWorkerArtifacts,
		planningResult.PodName,
		planningResult.InputConfigMapName,
	)
	if planningResult.Plan == nil || planningResult.Input == nil {
		return planInputError(
			clabernetesinternaldeviceplan.ErrorInvariant,
			"nodePlan",
			"successful planning worker returned no finalized input and plan",
		)
	}
	initialPlanInput := planInput
	planInput = *planningResult.Input
	sessionImagesCurrent, err := revalidateSessionImages(
		ctx,
		node.GetNamespace(),
		initialPlanInput,
		planInput,
		metadataResolver,
		profile.PullSecrets,
		clabernetesconstants.Version,
	)
	if err != nil {
		return err
	}
	if !sessionImagesCurrent {
		if err = deletePlannerSessionOutput(
			ctx,
			r.Client,
			node.GetNamespace(),
			planningResult.PodName,
		); err != nil {
			return err
		}

		return nil
	}
	certificateResolution, err := r.CertificateReconciler.Resolve(
		ctx,
		node,
		planInput.TopologyName,
		planningResult.Certificates,
	)
	if err != nil {
		return wrapApplyError(node, applyKindSecret, "reconciling certificate Secret", err)
	}
	if !reflect.DeepEqual(planInput.Certificates, certificateResolution.Inputs) ||
		planningResult.CertificateSecret != certificateResolution.SecretName {
		if err = deletePlannerSessionOutput(
			ctx,
			r.Client,
			node.GetNamespace(),
			planningResult.PodName,
		); err != nil {
			return err
		}

		// Certificate material is intentionally outside the initial cache identity. If its
		// immutable Secret was deleted and reissued, discard the stale result and let the next
		// reconcile conduct one new session with the replacement digests.
		return nil
	}
	sensitiveValues = screenSensitiveValues(
		declaredText,
		sensitiveValues,
		certificateResolution.SensitiveValues,
	)
	if err = clabernetesinternaldirectpod.ValidatePlan(*planningResult.Plan); err != nil {
		return err
	}
	if err = r.PlanArtifactReconciler.Verify(ctx, node, *planningResult.Plan); err != nil {
		if errors.Is(err, ErrPlanArtifactMissing) {
			// The generated artifacts a cached plan references were removed; drop the cached
			// result so the next reconcile plans and persists them again.
			if deleteErr := deletePlannerSessionOutput(
				ctx,
				r.Client,
				node.GetNamespace(),
				planningResult.PodName,
			); deleteErr != nil {
				return deleteErr
			}

			return nil
		}

		return err
	}
	artifactPayloads, err := PlanArtifactReferences(node, *planningResult.Plan)
	if err != nil {
		return err
	}
	canonicalPlan, err := planningResult.Plan.CanonicalJSON()
	if err != nil {
		return err
	}
	canonicalInput, err := planInput.CanonicalJSON()
	if err != nil {
		return err
	}
	probeResolution, err := r.resolveDirectProbePolicies(
		ctx,
		node,
		profile,
		groupMembers,
		nodesByName,
	)
	if err != nil {
		return wrapApplyError(node, applyKindSecret, "reconciling probe Secret", err)
	}
	// The planner finalized these artifacts before it saw any probe credentials. A password
	// that also appears in them (for example, Cumulus VX's package default) is not a probe
	// Secret leak. Keep screening other Secret sources, and any probe password absent from
	// the already-generated artifacts.
	publicProbeText := append(slices.Clone(declaredText), canonicalPlan, canonicalInput)
	sensitiveValues = append(sensitiveValues,
		screenSensitiveValues(publicProbeText, probeResolution.SensitiveValues)...)
	persistentVolumeClaims, err := r.reconcileDirectPersistentVolumeClaims(
		ctx,
		groupMembers,
		nodesByName,
		profile,
	)
	if err != nil {
		return wrapApplyError(node, applyKindClaim, "reconciling persistent volume claim", err)
	}
	directExposedPorts, err := compileDirectExposedPorts(
		*planningResult.Plan,
		profile,
		groupMembers,
		nodesByName,
	)
	if err != nil {
		return err
	}
	nodeSelector, err := r.directNodeSelector(profile, planInput.Images)
	if err != nil {
		return err
	}
	labels, annotations := r.directMetadata(node)
	annotations[clabernetesinternaldirectpod.NodeUIDAnnotation] = string(node.GetUID())
	deviceStateResets := map[string]string{}
	for _, memberName := range groupMembers {
		member := nodesByName[memberName]
		if member == nil {
			continue
		}
		token := member.GetAnnotations()[clabernetesinternaldirectpod.DeviceStateResetAnnotation]
		if token != "" {
			deviceStateResets[string(member.GetUID())] = token
		}
	}
	owner := *metav1.NewControllerRef(node,
		clabernetesapisv1alpha1.SchemeGroupVersion.WithKind(nodeCRKind))
	primaryContainerResources, err := r.directPrimaryContainerResources(
		profile,
		*planningResult.Plan,
	)
	if err != nil {
		return err
	}
	renderOptions := clabernetesinternaldirectpod.Options{
		Name: node.GetName(), Namespace: node.GetNamespace(),
		PreparationImage:           r.DirectRuntimeImage,
		ConnectivityImage:          r.DirectRuntimeImage,
		TelemetryEnvironment:       clabernetesinternaltelemetry.PodEnvironment(),
		ServiceAccountName:         directRuntimeServiceAccountName(),
		EnableApplicationLogBroker: true,
		ImagePullSecrets:           imagePullSecrets,
		Labels:                     labels,
		Annotations:                annotations,
		CertificateSecretName:      certificateResolution.SecretName,
		CertificateInputs:          certificateResolution.Inputs,
		EntropySecretName:          entropyResolution.SecretName,
		ProbeSecretName:            probeResolution.SecretName,
		ProbePolicies:              probeResolution.Policies,
		OwnerReferences:            []metav1.OwnerReference{owner},
		NodeSelector:               nodeSelector,
		Tolerations:                slices.Clone(profile.Tolerations),
		Affinity:                   profile.Affinity.DeepCopy(),
		PrimaryContainerResources:  primaryContainerResources,
		ApplicationImagePullPolicy: profile.ImagePullPolicy,
		Payloads: append(
			slices.Clone(planInput.Payloads),
			artifactPayloads...,
		),
		PersistentVolumeClaims:     persistentVolumeClaims,
		DeviceStateResets:          deviceStateResets,
		EnableContainerStopSignals: r.configManagerGetter().GetContainerStopSignals(),
		NetworkIsolation:           profile.NetworkIsolation,
	}
	existingDeployment, err := r.currentOwnedDirectDeployment(ctx, node)
	if err != nil {
		return err
	}
	renderOptions.StartupGate, err = r.startupHostGate(ctx, node, existingDeployment)
	if err != nil {
		return err
	}
	// Run state and restart requests are operational state: they shape the rendered workload
	// but never the plan, so changing them neither replans nor touches other Nodes.
	renderOptions.Stopped = node.Spec.IsStopped()
	renderOptions.RestartTokens = directRestartTokens(groupMembers, nodesByName, existingDeployment)
	connectivityDecision, err := r.directConnectivityRevision(
		ctx,
		node,
		existingDeployment,
		planInput,
		*planningResult.Plan,
		renderOptions,
		planInput.Payloads,
	)
	if err != nil {
		return err
	}
	connectivityRevision := connectivityDecision.Revision
	coldReferences := connectivityDecision.ColdReferences
	retainPod := connectivityDecision.RetainPod
	linkLifecycleMode := connectivityDecision.LifecycleMode
	statusPlan := *planningResult.Plan
	if retainPod {
		statusPlan = connectivityDecision.AppliedPlan
	}
	desiredPlanDigest, err := planningResult.Plan.Digest()
	if err != nil {
		return err
	}
	var keepPlanConfigMapName string
	var keepConnectivityRevisionConfigMapName string
	var currentDeployment *k8sappsv1.Deployment
	if retainPod {
		connectivityRevisionConfigMap, err := r.ConnectivityRevisionConfigMapReconciler.Ensure(
			ctx,
			node,
			connectivityRevision,
		)
		if err != nil {
			return wrapApplyError(
				node, applyKindConfigMap, "reconciling connectivity revision ConfigMap", err,
			)
		}
		if linkLifecycleMode == clabernetesinternaldeviceplan.LinkApplyLive {
			connectivityLifecycleAction := directConnectivityLifecycleAction{
				Mode: linkLifecycleMode, PlanDigest: connectivityRevision.DesiredPlanDigest,
				AffectedNodeIDs: slices.Clone(connectivityDecision.AffectedNodeIDs),
			}
			_, err = r.ConnectivityRevisionConfigMapReconciler.
				RecordLifecycleAction(
					ctx,
					node,
					connectivityRevisionConfigMap,
					connectivityLifecycleAction,
				)
			if err != nil {
				return wrapApplyError(
					node, applyKindConfigMap, "recording connectivity lifecycle action", err,
				)
			}
		} else {
			connectivityLifecycleAction := directConnectivityLifecycleActionFrom(
				connectivityRevisionConfigMap,
				connectivityRevision.DesiredPlanDigest,
			)
			linkLifecycleMode = connectivityLifecycleAction.Mode
		}
		currentDeployment = existingDeployment
		keepPlanConfigMapName = coldReferences.PlanConfigMapName
		keepConnectivityRevisionConfigMapName = coldReferences.ConnectivityRevisionConfigMapName
		// The retained Pod still mounts the cold planning input.
		keepWorkerArtifacts[coldReferences.InputConfigMapName] = true
	} else {
		connectivityRevision, err = clabernetesinternaldirectruntime.NewConnectivityRevision(
			planInput,
			*planningResult.Plan,
			planInput,
			*planningResult.Plan,
		)
		if err != nil {
			return err
		}
		connectivityRevisionConfigMap, err := r.ConnectivityRevisionConfigMapReconciler.Ensure(
			ctx,
			node,
			connectivityRevision,
		)
		if err != nil {
			return wrapApplyError(
				node, applyKindConfigMap, "reconciling connectivity revision ConfigMap", err,
			)
		}
		planConfigMap, _, planErr := r.PlanConfigMapReconciler.Ensure(ctx, node, PlanArtifact{
			Plan: canonicalPlan, NormalizedInputs: canonicalInput,
			SensitiveValues: sensitiveValues,
		})
		if planErr != nil {
			return wrapApplyError(
				node, applyKindConfigMap, "reconciling plan ConfigMap", planErr,
			)
		}
		renderOptions.PlanConfigMapName = planConfigMap.GetName()
		renderOptions.InputConfigMapName = planningResult.InputConfigMapName
		renderOptions.ConnectivityRevisionConfigMapName = connectivityRevisionConfigMap.GetName()
		if linkLifecycleMode == clabernetesinternaldeviceplan.LinkApplyRecreate {
			renderOptions.LinkLifecycleMode = linkLifecycleMode
			renderOptions.LinkLifecyclePlanDigest = desiredPlanDigest
		}
		deployment, renderErr := clabernetesinternaldirectpod.Render(*planningResult.Plan,
			renderOptions)
		if renderErr != nil {
			return renderErr
		}
		currentDeployment, err = r.reconcileDirectDeployment(ctx, node, deployment)
		if err != nil {
			return err
		}
		keepPlanConfigMapName = planConfigMap.GetName()
		keepConnectivityRevisionConfigMapName = connectivityRevisionConfigMap.GetName()
	}
	// The expose Service requests the management address the applied plan configures;
	// status.directManagement reports the same value after status is written later
	// in this reconcile.
	var statusManagement map[string]clabernetesinternaldeviceplan.ManagementPlan
	if profile.UseNodeMgmtIpv4Address || profile.UseNodeMgmtIpv6Address {
		statusManagement = directManagementPlansByNodeID(statusPlan)
	}
	for _, memberName := range groupMembers {
		member := nodesByName[memberName]
		if member == nil {
			continue
		}
		if serviceErr := r.reconcileDirectFabricService(
			ctx,
			member,
			node.GetName(),
		); serviceErr != nil {
			return wrapServiceApplyError(member, "reconciling fabric Service", serviceErr)
		}
		if serviceErr := r.reconcileDirectAliasServices(
			ctx,
			member,
			node.GetName(),
		); serviceErr != nil {
			return wrapServiceApplyError(member, "reconciling alias Services", serviceErr)
		}
		renderedService := r.ServiceReconciler.RenderDirectExposeService(
			member,
			node.GetName(),
			profile,
			directExposedPorts[memberName],
			directManagementStatus(statusManagement[string(member.GetUID())]),
		)
		loadBalancerAddress, serviceErr := r.reconcileRenderedExposeService(
			ctx,
			member,
			renderedService,
		)
		if serviceErr != nil {
			return wrapServiceApplyError(member, "reconciling expose Service", serviceErr)
		}
		if directExposedPorts[memberName] != nil {
			directExposedPorts[memberName].LoadBalancerAddress = loadBalancerAddress
		}
	}
	if err = r.updateDirectStatuses(
		ctx,
		node,
		statusPlan,
		currentDeployment,
		groupMembers,
		nodesByName,
		directExposedPorts,
		profile,
		linkLifecycleMode,
	); err != nil {
		return err
	}

	if err = r.garbageCollectDirectProbeSecrets(ctx, node, probeResolution.SecretName); err != nil {
		return err
	}

	if err = r.PlanConfigMapReconciler.GarbageCollect(
		ctx,
		node,
		keepPlanConfigMapName,
	); err != nil {
		return err
	}

	keepArtifactNames, err := PlanArtifactObjectNames(node, statusPlan)
	if err != nil {
		return err
	}
	// The desired plan's artifacts are retained alongside the applied plan's: a retained Pod keeps
	// running the accepted plan, and the next reconcile must not have to plan again merely because
	// the interface-derived configuration regenerated.
	desiredArtifactNames, err := PlanArtifactObjectNames(node, *planningResult.Plan)
	if err != nil {
		return err
	}
	for name := range desiredArtifactNames {
		keepArtifactNames[name] = true
	}
	if err = r.PlanArtifactReconciler.GarbageCollect(
		ctx,
		node,
		keepArtifactNames,
	); err != nil {
		return err
	}

	if err = r.ConnectivityRevisionConfigMapReconciler.GarbageCollect(
		ctx,
		node,
		keepConnectivityRevisionConfigMapName,
	); err != nil {
		return err
	}

	if err = r.garbageCollectWorkerArtifacts(ctx, node, keepWorkerArtifacts); err != nil {
		return err
	}
	captureDirectObservation(
		ctx,
		node,
		statusPlan,
		currentDeployment,
		groupMembers,
		nodesByName,
		directExposedPorts,
		profile,
		linkLifecycleMode,
	)
	return nil
}

// directRestartTokens resolves the restart token each group member's workload carries. A Node's
// c9s.run/restart-requested annotation wins; without it the token the current workload already
// handled is kept. Removing the annotation, or a Topology drift update dropping it, therefore
// never replaces the Pod, and only a token that differs from the handled one rolls it, once.
func directRestartTokens(
	groupMembers []string,
	nodesByName map[string]*clabernetesapisv1alpha1.Node,
	existing *k8sappsv1.Deployment,
) map[string]string {
	handled := map[string]string{}
	if existing != nil {
		templateAnnotations := existing.Spec.Template.Annotations
		handled = clabernetesinternaldirectpod.DecodeNodeTokens(
			templateAnnotations[clabernetesinternaldirectpod.RestartTokensAnnotation],
		)
	}
	tokens := map[string]string{}
	for _, memberName := range groupMembers {
		member := nodesByName[memberName]
		if member == nil {
			continue
		}
		nodeID := string(member.GetUID())
		token := member.GetAnnotations()[clabernetesinternaldirectpod.RestartRequestedAnnotation]
		if token == "" {
			token = handled[nodeID]
		}
		if token != "" {
			tokens[nodeID] = token
		}
	}

	return tokens
}

func (r *Reconciler) reconcileDirectSecondary(
	ctx context.Context,
	node *clabernetesapisv1alpha1.Node,
) error {
	if err := r.deleteIfOwned(ctx, node, &k8sappsv1.Deployment{}, node.GetName()); err != nil {
		return err
	}
	if err := r.PlanConfigMapReconciler.GarbageCollect(ctx, node); err != nil {
		return err
	}
	if err := r.PlanArtifactReconciler.GarbageCollect(ctx, node, nil); err != nil {
		return err
	}

	return r.ConnectivityRevisionConfigMapReconciler.GarbageCollect(ctx, node, "")
}

func seedImageInputs(
	values []clabernetesinternaldeviceplan.ImageInput,
) []clabernetesinternaldeviceplan.ImageInput {
	result := slices.Clone(values)
	for index := range result {
		// The declared role only identifies controller-side resolution. The attached planner
		// associates every imported role for this same source with these metadata in memory.
		result[index].Role = ""
	}

	return result
}

func revalidateSessionImages(
	ctx context.Context,
	namespace string,
	initial, final clabernetesinternaldeviceplan.Input,
	resolver ImageMetadataResolver,
	pullSecrets []string,
	plannerRevision string,
) (bool, error) {
	added := []clabernetesinternaldeviceplan.ImageInput{}
	requirements := []clabernetesinternaldeviceplan.ImageRequirement{}
	for _, image := range final.Images {
		known := false
		for _, seed := range initial.Images {
			if seed.NodeID == image.NodeID &&
				(seed.SourceReference == image.SourceReference ||
					seed.DigestReference == image.SourceReference) {
				known = true

				break
			}
		}
		if known {
			continue
		}
		added = append(added, image)
		requirements = append(requirements, clabernetesinternaldeviceplan.ImageRequirement{
			NodeID: image.NodeID, Role: image.Role, SourceReference: image.SourceReference,
		})
	}
	if len(requirements) == 0 {
		return true, nil
	}
	inputDigest, err := initial.Digest()
	if err != nil {
		return false, err
	}
	resolution, err := resolver.Resolve(ctx, namespace,
		clabernetesinternaldeviceplan.ImageDiscovery{
			SchemaVersion: initial.SchemaVersion, Compatibility: initial.Compatibility,
			InputDigest: inputDigest,
			Planner: clabernetesinternaldeviceplan.PlannerIdentity{
				Name: "clabernetes-session-cache", Revision: plannerRevision,
			},
			Images: requirements,
		},
		pullSecrets,
	)
	if err != nil {
		return false, err
	}

	return reflect.DeepEqual(added, resolution.Images), nil
}

func deletePlannerSessionOutput(
	ctx context.Context,
	client ctrlruntimeclient.Client,
	namespace,
	name string,
) error {
	staleOutput := &k8scorev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Namespace: namespace, Name: name,
	}}
	if err := client.Delete(ctx, staleOutput); err != nil &&
		!apimachineryerrors.IsNotFound(err) {
		return fmt.Errorf("invalidating stale planner session result: %w", err)
	}

	return nil
}

func compileDirectExposedPorts(
	plan clabernetesinternaldeviceplan.Plan,
	profile *ResolvedProfile,
	groupMembers []string,
	nodesByName map[string]*clabernetesapisv1alpha1.Node,
) (map[string]*clabernetesapisv1alpha1.NodeExposedPorts, error) {
	result := make(map[string]*clabernetesapisv1alpha1.NodeExposedPorts, len(groupMembers))
	if profile == nil {
		return nil, planInputError(
			clabernetesinternaldeviceplan.ErrorInvalidInput,
			"nodeProfile",
			"resolved profile is nil",
		)
	}
	if profile.ExposeType == exposeTypeNone {
		return result, nil
	}
	nodesByID := make(map[string]*clabernetesapisv1alpha1.Node, len(groupMembers))
	explicit := make(map[string]map[string]bool, len(groupMembers))
	for _, name := range groupMembers {
		node := nodesByName[name]
		if node == nil {
			continue
		}
		nodeID := string(node.GetUID())
		nodesByID[nodeID] = node
		explicit[nodeID] = map[string]bool{}
		for _, raw := range node.Spec.Ports {
			port, err := clabernetesutilcontainerlab.ProcessPortDefinition(raw)
			if err != nil {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorInvalidInput,
					"nodes."+name+".ports",
					"destination port is invalid",
				)
			}
			explicit[nodeID][fmt.Sprintf(
				"%d/%s",
				port.DestinationPort,
				strings.ToUpper(port.Protocol),
			)] = true
		}
	}
	portsByNode := map[string]map[string]clabernetesapisv1alpha1.NodeExposedPort{}
	// portOwners tracks which member holds each Pod destination port. Group members share one
	// Pod network namespace, so a port can only belong to one member: explicitly declared ports
	// take precedence over image-derived ones, image-derived duplicates follow first-member-wins
	// exactly like containerlab's first-come allocation on a shared namespace.
	portOwners := map[string]string{}
	for _, container := range plan.Containers {
		if nodesByID[container.NodeID] == nil {
			return nil, planInputError(
				clabernetesinternaldeviceplan.ErrorInvariant,
				"nodePlan.containers",
				"planned container belongs to an unknown workload Node",
			)
		}
		if portsByNode[container.NodeID] == nil {
			portsByNode[container.NodeID] = map[string]clabernetesapisv1alpha1.NodeExposedPort{}
		}
		for _, planned := range container.Ports {
			protocol := strings.ToUpper(planned.Protocol)
			key := fmt.Sprintf("%d/%s", planned.Number, protocol)
			if profile.DisableAutoExpose && !explicit[container.NodeID][key] {
				continue
			}
			if owner, taken := portOwners[key]; taken && owner != container.NodeID {
				if explicit[container.NodeID][key] && explicit[owner][key] {
					return nil, planInputError(
						clabernetesinternaldeviceplan.ErrorUnsupported,
						"services.ports",
						"grouped direct Nodes expose the same Pod destination port",
					)
				}
				if !explicit[container.NodeID][key] {
					continue
				}
				delete(portsByNode[owner], key)
			}
			portOwners[key] = container.NodeID
			portsByNode[container.NodeID][key] = clabernetesapisv1alpha1.NodeExposedPort{
				DestinationPort: planned.Number,
				ExposePort:      planned.Number,
				Protocol:        protocol,
			}
		}
	}
	// Auto expose keeps containerlab parity: unless disabled, every member also exposes the default
	// NOS port set. The group shares one Pod network namespace, so a destination port already
	// planned, declared, or claimed by an earlier member is skipped -- first member wins,
	// matching containerlab's first-come allocation.
	if !profile.DisableAutoExpose {
		claimed := map[string]bool{}
		for _, ports := range portsByNode {
			for key := range ports {
				claimed[key] = true
			}
		}
		sortedMembers := slices.Clone(groupMembers)
		slices.Sort(sortedMembers)
		for _, name := range sortedMembers {
			node := nodesByName[name]
			if node == nil {
				continue
			}
			nodeID := string(node.GetUID())
			for _, port := range defaultExposePorts() {
				protocol := strings.ToUpper(port.Protocol)
				key := fmt.Sprintf("%d/%s", port.DestinationPort, protocol)
				if claimed[key] {
					continue
				}
				claimed[key] = true
				if portsByNode[nodeID] == nil {
					portsByNode[nodeID] = map[string]clabernetesapisv1alpha1.NodeExposedPort{}
				}
				portsByNode[nodeID][key] = clabernetesapisv1alpha1.NodeExposedPort{
					DestinationPort: port.DestinationPort,
					ExposePort:      port.DestinationPort,
					Protocol:        protocol,
				}
			}
		}
	}
	owners := map[string]string{}
	for _, name := range groupMembers {
		node := nodesByName[name]
		if node == nil {
			continue
		}
		ports := make(
			[]clabernetesapisv1alpha1.NodeExposedPort,
			0,
			len(portsByNode[string(node.GetUID())]),
		)
		for key, port := range portsByNode[string(node.GetUID())] {
			if owner := owners[key]; owner != "" && owner != name {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorUnsupported,
					"services.ports",
					"grouped direct Nodes expose the same Pod destination port",
				)
			}
			owners[key] = name
			ports = append(ports, port)
		}
		slices.SortFunc(ports, func(left, right clabernetesapisv1alpha1.NodeExposedPort) int {
			if left.Protocol != right.Protocol {
				return strings.Compare(left.Protocol, right.Protocol)
			}

			return left.DestinationPort - right.DestinationPort
		})
		if len(ports) != 0 {
			result[name] = &clabernetesapisv1alpha1.NodeExposedPorts{
				Ports: ports,
			}
		}
	}

	return result, nil
}

func (r *Reconciler) directUnavailable(
	node *clabernetesapisv1alpha1.Node,
	reason string,
) error {
	return fmt.Errorf(
		"%w: Node %s/%s was not reconciled (%s); there is no fallback runtime",
		clabernetesinternaldeviceruntime.ErrDirectRuntimeUnavailable,
		node.GetNamespace(),
		node.GetName(),
		reason,
	)
}

func (r *Reconciler) resolveDirectProfile(
	ctx context.Context,
	node *clabernetesapisv1alpha1.Node,
	groupMembers []string,
	nodesByName map[string]*clabernetesapisv1alpha1.Node,
) (*ResolvedProfile, error) {
	profileName, err := resolveGroupProfileReference(
		node.GetName(),
		groupMembers,
		nodesByName,
	)
	if err != nil {
		return nil, err
	}
	var profile *clabernetesapisv1alpha1.NodeProfile
	if profileName != "" {
		profile = &clabernetesapisv1alpha1.NodeProfile{}
		if err = r.Client.Get(ctx, ctrlruntimeclient.ObjectKey{
			Namespace: node.GetNamespace(), Name: profileName,
		}, profile); err != nil {
			return nil, fmt.Errorf(
				"resolving direct-runtime NodeProfile %q: %w",
				profileName,
				err,
			)
		}
	}

	return ResolveProfile(node, profile, r.configManagerGetter)
}

func validateDirectProfile(profile *ResolvedProfile) error {
	if profile == nil {
		return planInputError(
			clabernetesinternaldeviceplan.ErrorInvalidInput,
			"nodeProfile",
			"resolved profile is nil",
		)
	}
	return nil
}

func (r *Reconciler) reconcileDirectPersistentVolumeClaims(
	ctx context.Context,
	groupMembers []string,
	nodesByName map[string]*clabernetesapisv1alpha1.Node,
	profile *ResolvedProfile,
) (map[string]string, error) {
	result := map[string]string{}
	for _, memberName := range groupMembers {
		member := nodesByName[memberName]
		if member == nil || member.GetUID() == "" {
			return nil, planInputError(
				clabernetesinternaldeviceplan.ErrorMissingInput,
				"nodes."+memberName,
				"persistent direct workload member identity is unresolved",
			)
		}
		claimName, err := r.reconcilePersistentVolumeClaim(ctx, member, profile)
		if err != nil {
			return nil, fmt.Errorf(
				"reconciling direct persistence for Node %s/%s: %w",
				member.GetNamespace(),
				member.GetName(),
				err,
			)
		}
		if claimName != "" {
			result[string(member.GetUID())] = claimName
		}
	}

	return result, nil
}

func (r *Reconciler) resolveDirectPayloads(
	ctx context.Context,
	namespace string,
	groupMembers []string,
	nodesByName map[string]*clabernetesapisv1alpha1.Node,
) ([]clabernetesinternaldeviceplan.PayloadInput, error) {
	result := []clabernetesinternaldeviceplan.PayloadInput{}
	destinations := map[string]string{}
	seen := map[string]bool{}
	reader := r.apiReader
	if reader == nil {
		reader = r.Client
	}
	for _, name := range groupMembers {
		node := nodesByName[name]
		if node == nil {
			continue
		}
		for index, declaration := range node.Spec.FilesFromConfigMap {
			field := fmt.Sprintf("nodes.%s.filesFromConfigMap[%d]", name, index)
			if declaration.ConfigMapName == "" {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorMissingInput,
					field+".configMapName",
					"ConfigMap name is required",
				)
			}
			configMap := &k8scorev1.ConfigMap{}
			if err := reader.Get(ctx, ctrlruntimeclient.ObjectKey{
				Namespace: namespace,
				Name:      declaration.ConfigMapName,
			}, configMap); err != nil {
				return nil, fmt.Errorf("resolving direct payload %s: %w", field, err)
			}
			keys := []string{declaration.ConfigMapPath}
			if declaration.ConfigMapPath == "" {
				keys = configMapPayloadKeys(configMap)
				if len(keys) == 0 {
					return nil, planInputError(
						clabernetesinternaldeviceplan.ErrorMissingInput,
						field+".configMapPath",
						"ConfigMap has no file keys",
					)
				}
			}
			mode, modeErr := directPayloadMode(declaration.Mode)
			if modeErr != nil {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorInvalidInput,
					field+".mode",
					modeErr.Error(),
				)
			}
			baseDestination, destinationErr := directPayloadDestination(declaration.FilePath)
			if destinationErr != nil {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorInvalidInput,
					field+".filePath",
					destinationErr.Error(),
				)
			}
			for _, key := range keys {
				content, contentErr := configMapPayloadContent(configMap, key)
				if contentErr != nil {
					return nil, planInputError(
						clabernetesinternaldeviceplan.ErrorMissingInput,
						field+".configMapPath",
						contentErr.Error(),
					)
				}
				destination := baseDestination
				if declaration.ConfigMapPath == "" {
					if path.Base(key) != key || key == "." || key == ".." {
						return nil, planInputError(
							clabernetesinternaldeviceplan.ErrorInvalidInput,
							field+".configMapPath",
							"ConfigMap key is not a portable relative file name",
						)
					}
					destination = path.Join(baseDestination, key)
				}
				payload := directPayloadInput(
					node,
					clabernetesinternaldeviceplan.PayloadConfigMap,
					namespace+"/"+configMap.GetName()+":"+key,
					clabernetesinternaldeviceplan.Digest(content),
					destination,
					mode,
				)
				if err := appendDirectPayload(&result, destinations, seen, payload); err != nil {
					return nil, err
				}
			}
		}
		for index, declaration := range node.Spec.FilesFromSecret {
			field := fmt.Sprintf("nodes.%s.filesFromSecret[%d]", name, index)
			if declaration.SecretName == "" {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorMissingInput,
					field+".secretName",
					"Secret name is required",
				)
			}
			secret := &k8scorev1.Secret{}
			if err := reader.Get(ctx, ctrlruntimeclient.ObjectKey{
				Namespace: namespace,
				Name:      declaration.SecretName,
			}, secret); err != nil {
				return nil, fmt.Errorf("resolving direct payload %s: %w", field, err)
			}
			keys := []string{declaration.SecretPath}
			if declaration.SecretPath == "" {
				keys = secretPayloadKeys(secret)
				if len(keys) == 0 {
					return nil, planInputError(
						clabernetesinternaldeviceplan.ErrorMissingInput,
						field+".secretPath",
						"Secret has no data keys",
					)
				}
			}
			mode, modeErr := directPayloadMode(declaration.Mode)
			if modeErr != nil {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorInvalidInput,
					field+".mode",
					modeErr.Error(),
				)
			}
			baseDestination, destinationErr := directPayloadDestination(declaration.FilePath)
			if destinationErr != nil {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorInvalidInput,
					field+".filePath",
					destinationErr.Error(),
				)
			}
			for _, key := range keys {
				content, exists := secret.Data[key]
				if !exists {
					return nil, planInputError(
						clabernetesinternaldeviceplan.ErrorMissingInput,
						field+".secretPath",
						"Secret data key does not exist",
					)
				}
				destination := baseDestination
				if declaration.SecretPath == "" {
					if path.Base(key) != key || key == "." || key == ".." {
						return nil, planInputError(
							clabernetesinternaldeviceplan.ErrorInvalidInput,
							field+".secretPath",
							"Secret key is not a portable relative file name",
						)
					}
					destination = path.Join(baseDestination, key)
				}
				payload := directPayloadInput(
					node,
					clabernetesinternaldeviceplan.PayloadSecret,
					namespace+"/"+secret.GetName()+":"+key,
					clabernetesinternaldeviceplan.Digest(content),
					destination,
					mode,
				)
				payload.Sensitive = true
				if err := appendDirectPayload(&result, destinations, seen, payload); err != nil {
					return nil, err
				}
			}
		}
		for index, declaration := range node.Spec.FilesFromURL {
			field := fmt.Sprintf("nodes.%s.filesFromURL[%d]", name, index)
			reference, referenceErr := url.ParseRequestURI(declaration.URL)
			if referenceErr != nil || reference.Host == "" ||
				(reference.Scheme != "http" && reference.Scheme != "https") ||
				reference.User != nil {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorInvalidInput,
					field+".url",
					"URL must be an absolute HTTP(S) URL without embedded credentials",
				)
			}
			if !validDirectPayloadDigest(declaration.Digest) {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorMissingInput,
					field+".digest",
					"direct URL payload requires a sha256 digest",
				)
			}
			destination, destinationErr := directPayloadDestination(declaration.FilePath)
			if destinationErr != nil {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorInvalidInput,
					field+".filePath",
					destinationErr.Error(),
				)
			}
			payload := directPayloadInput(
				node,
				clabernetesinternaldeviceplan.PayloadURL,
				declaration.URL,
				declaration.Digest,
				destination,
				0o444,
			)
			if err := appendDirectPayload(&result, destinations, seen, payload); err != nil {
				return nil, err
			}
		}
	}

	return result, nil
}

func configMapPayloadKeys(configMap *k8scorev1.ConfigMap) []string {
	keys := make([]string, 0, len(configMap.Data)+len(configMap.BinaryData))
	for key := range configMap.Data {
		keys = append(keys, key)
	}
	for key := range configMap.BinaryData {
		if _, exists := configMap.Data[key]; !exists {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)

	return keys
}

func configMapPayloadContent(configMap *k8scorev1.ConfigMap, key string) ([]byte, error) {
	text, hasText := configMap.Data[key]
	binaryData, hasBinary := configMap.BinaryData[key]
	if hasText && hasBinary {
		return nil, fmt.Errorf("ConfigMap key %q is ambiguous", key)
	}
	if hasText {
		return []byte(text), nil
	}
	if hasBinary {
		return slices.Clone(binaryData), nil
	}

	return nil, fmt.Errorf("ConfigMap key %q does not exist", key)
}

func secretPayloadKeys(secret *k8scorev1.Secret) []string {
	keys := make([]string, 0, len(secret.Data))
	for key := range secret.Data {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	return keys
}

func directPayloadMode(value string) (uint32, error) {
	switch value {
	case "", "read":
		return 0o444, nil
	case "execute":
		return 0o555, nil
	default:
		return 0, errors.New("payload mode must be read or execute")
	}
}

func directPayloadDestination(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", errors.New("payload destination is empty")
	}
	if !path.IsAbs(value) {
		value = "/" + value
	}
	value = path.Clean(value)
	if value == "/" {
		return "", errors.New("payload destination must not be the filesystem root")
	}

	return value, nil
}

func validDirectPayloadDigest(value string) bool {
	encoded, ok := strings.CutPrefix(value, "sha256:")
	if !ok || len(encoded) != 64 {
		return false
	}
	decoded, err := hex.DecodeString(encoded)

	return err == nil && len(decoded) == 32
}

func directPayloadInput(
	node *clabernetesapisv1alpha1.Node,
	kind clabernetesinternaldeviceplan.PayloadKind,
	reference,
	digest,
	destination string,
	mode uint32,
) clabernetesinternaldeviceplan.PayloadInput {
	identity := strings.Join([]string{
		string(
			node.GetUID(),
		), string(kind), reference, digest, destination, fmt.Sprintf("%o", mode),
	}, "\x00")
	id := strings.TrimPrefix(clabernetesinternaldeviceplan.Digest([]byte(identity)), "sha256:")[:24]

	return clabernetesinternaldeviceplan.PayloadInput{
		ID: "payload-" + id, NodeID: string(node.GetUID()), Kind: kind,
		Reference: reference, Digest: digest, Destination: destination, Mode: mode,
	}
}

func appendDirectPayload(
	result *[]clabernetesinternaldeviceplan.PayloadInput,
	destinations map[string]string,
	seen map[string]bool,
	payload clabernetesinternaldeviceplan.PayloadInput,
) error {
	// Declarations landing on one destination conflict only when their content or mode
	// differs. Grouped nodes legitimately declare the same file — a shared license is staged
	// once per member ConfigMap, so the references differ while the bytes are identical — and
	// identical bytes cannot conflict.
	signature := payload.Digest + "\x00" + fmt.Sprintf("%o", payload.Mode)
	if existing, exists := destinations[payload.Destination]; exists && existing != signature {
		return planInputError(
			clabernetesinternaldeviceplan.ErrorInvalidInput,
			"payloads.destination",
			"grouped payload declarations conflict at "+payload.Destination,
		)
	}
	destinations[payload.Destination] = signature
	key := payload.NodeID + "\x00" + payload.Destination + "\x00" + signature
	if !seen[key] {
		*result = append(*result, payload)
		seen[key] = true
	}

	return nil
}

// managementMeshTunnelSpan is the usable kernel VXLAN identifier space (1 .. 2^24-1; VNI 0 is
// reserved). Link wire ids need no carve-out: they travel the userspace wire on its own port
// and can never reach the mesh VTEP.
const managementMeshTunnelSpan = 1<<24 - 1

// managementMeshIdentity derives the namespace's management mesh VNI and its deterministic
// gateway MAC. Every Pod of a namespace derives the same values, making the namespace one
// management L2 domain — mirroring the namespace-wide management address allocation.
func managementMeshIdentity(namespace string) (int, string) {
	sum := sha256.Sum256([]byte("c9s-management-mesh/" + namespace))

	tunnelID := 1 + int(binary.BigEndian.Uint32(sum[0:4]))%managementMeshTunnelSpan
	gatewayMAC := fmt.Sprintf("02:c9:%02x:%02x:%02x:%02x", sum[4], sum[5], sum[6], sum[7])

	return tunnelID, gatewayMAC
}

// directManagementInboundPorts returns the auto-expose default port set as management inbound
// translations; with auto expose disabled, inbound translation covers declared container ports
// only.
func directManagementInboundPorts(
	profile *ResolvedProfile,
) []clabernetesinternaldeviceplan.Port {
	if profile.DisableAutoExpose {
		return nil
	}

	defaults := defaultExposePorts()

	ports := make([]clabernetesinternaldeviceplan.Port, 0, len(defaults))

	for _, port := range defaults {
		ports = append(ports, clabernetesinternaldeviceplan.Port{
			Number:   port.DestinationPort,
			Protocol: port.Protocol,
		})
	}

	return ports
}

func compileDirectManagement(
	groupMembers []string,
	nodesByName map[string]*clabernetesapisv1alpha1.Node,
	mgmt *clabernetesapisv1alpha1.ManagementPolicy,
	inboundPorts []clabernetesinternaldeviceplan.Port,
) ([]clabernetesinternaldeviceplan.ManagementInput, error) {
	if mgmt != nil && mgmt.Disabled {
		for _, name := range groupMembers {
			if node := nodesByName[name]; node != nil &&
				(node.Spec.MgmtIPv4 != "" || node.Spec.MgmtIPv6 != "") {
				return nil, directNodeManagementError(
					node,
					"management",
					"explicit management addresses conflict with disabled management",
				)
			}
		}
		return nil, nil
	}
	if err := validateUniqueExplicitManagementAddresses(nodesByName); err != nil {
		return nil, directManagementError("addresses", err.Error())
	}
	settings := clabernetesapisv1alpha1.ManagementPolicy{}
	if mgmt != nil {
		settings = *mgmt
	}
	if err := applyDefaultManagementPolicy(&settings); err != nil {
		return nil, err
	}
	ipv4Pool, err := newDirectManagementPool(
		settings.IPv4Subnet,
		settings.IPv4Range,
		true,
	)
	if err != nil {
		return nil, directManagementError("ipv4-subnet", err.Error())
	}
	ipv6Pool, err := newDirectManagementPool(
		settings.IPv6Subnet,
		settings.IPv6Range,
		false,
	)
	if err != nil {
		return nil, directManagementError("ipv6-subnet", err.Error())
	}
	ipv4Allocations, err := allocateDirectManagementAddresses(
		nodesByName,
		ipv4Pool,
		func(node *clabernetesapisv1alpha1.Node) string { return node.Spec.MgmtIPv4 },
		settings.IPv4Gw,
	)
	if err != nil {
		return nil, directManagementError("ipv4-range", err.Error())
	}
	ipv6Allocations, err := allocateDirectManagementAddresses(
		nodesByName,
		ipv6Pool,
		func(node *clabernetesapisv1alpha1.Node) string { return node.Spec.MgmtIPv6 },
		settings.IPv6Gw,
	)
	if err != nil {
		return nil, directManagementError("ipv6-range", err.Error())
	}
	result := []clabernetesinternaldeviceplan.ManagementInput{}
	addresses := map[string]string{}
	for _, name := range groupMembers {
		node := nodesByName[name]
		if node == nil {
			continue
		}
		// Containerlab gives container-network-mode members no management identity of their
		// own: they share the namespace owner's interposed identity.
		if strings.HasPrefix(node.Spec.NetworkMode, "container:") {
			continue
		}
		ipv4, normalizeErr := normalizeDirectManagementAddress(node.Spec.MgmtIPv4, ipv4Pool)
		if normalizeErr != nil {
			return nil, directNodeManagementError(node, "mgmtIPv4", normalizeErr.Error())
		}
		if ipv4 == "" {
			ipv4 = ipv4Allocations[name]
		}
		if err = validateDirectManagementHostAddress(ipv4, ipv4Pool, settings.IPv4Gw); err != nil {
			return nil, directNodeManagementError(node, "mgmtIPv4", err.Error())
		}
		ipv6, normalizeErr := normalizeDirectManagementAddress(node.Spec.MgmtIPv6, ipv6Pool)
		if normalizeErr != nil {
			return nil, directNodeManagementError(node, "mgmtIPv6", normalizeErr.Error())
		}
		if ipv6 == "" {
			ipv6 = ipv6Allocations[name]
		}
		if err = validateDirectManagementHostAddress(ipv6, ipv6Pool, settings.IPv6Gw); err != nil {
			return nil, directNodeManagementError(node, "mgmtIPv6", err.Error())
		}
		if err = validateDirectManagementGateway(settings.IPv4Gw, ipv4, true); err != nil {
			return nil, directManagementError("ipv4-gw", err.Error())
		}
		if err = validateDirectManagementGateway(settings.IPv6Gw, ipv6, false); err != nil {
			return nil, directManagementError("ipv6-gw", err.Error())
		}
		for _, address := range []string{ipv4, ipv6} {
			if address == "" {
				continue
			}
			key := directManagementAddressIdentity(address)
			if existing := addresses[key]; existing != "" {
				return nil, directManagementError(
					"addresses",
					fmt.Sprintf("Nodes %q and %q use the same management address", existing, name),
				)
			}
			addresses[key] = name
		}
		meshTunnelID, meshGatewayMAC := managementMeshIdentity(node.GetNamespace())
		value := clabernetesinternaldeviceplan.ManagementInput{
			NodeID: string(node.GetUID()), IPv4: ipv4, IPv6: ipv6,
			InboundPorts: slices.Clone(inboundPorts),
			Mesh: &clabernetesinternaldeviceplan.ManagementMesh{
				TunnelID:   meshTunnelID,
				GatewayMAC: meshGatewayMAC,
			},
		}
		value.IPv4Gateway = settings.IPv4Gw
		value.IPv6Gateway = settings.IPv6Gw
		if node.Spec.DNS != nil {
			value.DNS = clabernetesinternaldeviceplan.DNSConfig{
				Servers: slices.Clone(node.Spec.DNS.Servers),
				Search:  slices.Clone(node.Spec.DNS.Search),
				Options: slices.Clone(node.Spec.DNS.Options),
			}
		}
		if value.IPv4 != "" || value.IPv4Gateway != "" || value.IPv6 != "" ||
			value.IPv6Gateway != "" || len(value.DNS.Servers) != 0 ||
			len(value.DNS.Search) != 0 || len(value.DNS.Options) != 0 {
			result = append(result, value)
		}
	}

	return result, nil
}

func (r *Reconciler) directNodeSelector(
	profile *ResolvedProfile,
	images []clabernetesinternaldeviceplan.ImageInput,
) (map[string]string, error) {
	if profile.NodeSelector != nil {
		return maps.Clone(profile.NodeSelector), nil
	}
	result := map[string]string{}
	for _, image := range images {
		selectors := r.configManagerGetter().GetNodeSelectorsByImage(image.SourceReference)
		for key, value := range selectors {
			if existing, exists := result[key]; exists && existing != value {
				return nil, planInputError(
					clabernetesinternaldeviceplan.ErrorUnsupported,
					"scheduling.nodeSelector",
					"direct application images require conflicting node selectors",
				)
			}
			result[key] = value
		}
	}

	return result, nil
}

func (r *Reconciler) directPrimaryContainerResources(
	profile *ResolvedProfile,
	plan clabernetesinternaldeviceplan.Plan,
) (map[string]*k8scorev1.ResourceRequirements, error) {
	resources := map[string]*k8scorev1.ResourceRequirements{}
	containers := make(map[string]clabernetesinternaldeviceplan.ContainerPlan, len(plan.Containers))
	for _, container := range plan.Containers {
		containers[container.ID] = container
	}

	for _, node := range plan.Nodes {
		primaryID := node.PrimaryContainerID
		if primaryID == "" && len(node.ContainerIDs) > 0 {
			primaryID = node.ContainerIDs[0]
		}

		container, exists := containers[primaryID]
		if !exists {
			continue
		}

		if profile.Resources != nil {
			resources[primaryID] = profile.Resources.ToCoreV1()

			continue
		}

		selected, err := r.configManagerGetter().GetResources(node.Kind, container.Image)
		if err != nil {
			return nil, planInputError(
				clabernetesinternaldeviceplan.ErrorInvalidInput,
				"config.deployment.resourcesByImage",
				err.Error(),
			)
		}
		if selected != nil {
			resources[primaryID] = selected
		}
	}

	return resources, nil
}

func (r *Reconciler) directMetadata(
	node *clabernetesapisv1alpha1.Node,
) (map[string]string, map[string]string) {
	globalAnnotations, globalLabels := r.configManagerGetter().GetAllMetadata()
	labels := map[string]string{}
	for key, value := range node.GetLabels() {
		if strings.HasPrefix(key, clabernetesconstants.LabelPrefix+"/") ||
			key == clabernetesconstants.LabelKubernetesName {
			continue
		}

		labels[key] = value
	}
	maps.Copy(labels, globalLabels)
	maps.Copy(labels, podSelectorLabels(node.GetName()))
	labels[clabernetesconstants.LabelKubernetesName] = node.GetName()
	if owner, ok := node.GetLabels()[clabernetesconstants.LabelTopologyOwner]; ok {
		labels[clabernetesconstants.LabelTopologyOwner] = owner
	}
	// The containerlab node name lets clients map a Pod back to the topology node without
	// reading the Node. Grouped Pods carry the primary's name, like c9s.run/topologyNode.
	if original, ok := node.GetLabels()[clabernetesconstants.LabelOriginalNodeName]; ok {
		labels[clabernetesconstants.LabelOriginalNodeName] = original
	}
	annotations := maps.Clone(node.GetAnnotations())
	if annotations == nil {
		annotations = map[string]string{}
	}
	maps.Copy(annotations, globalAnnotations)
	// Admission is controller state, not workload metadata. Enabling the global limit
	// must not change existing Pod templates and restart adopted workloads.
	delete(annotations, clabernetesconstants.AnnotationStartupAdmitted)
	delete(annotations, clabernetesconstants.AnnotationStartupHold)

	return labels, annotations
}

func (r *Reconciler) reconcileDirectDeployment(
	ctx context.Context,
	node *clabernetesapisv1alpha1.Node,
	rendered *k8sappsv1.Deployment,
) (*k8sappsv1.Deployment, error) {
	existing := &k8sappsv1.Deployment{}
	err := r.Client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(rendered), existing)
	if apimachineryerrors.IsNotFound(err) {
		if err = r.Client.Create(ctx, rendered); err != nil {
			return nil, &applyError{
				kind: applyKindDeployment, operation: "creating direct device Deployment",
				cause: err,
			}
		}

		return rendered, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading direct device Deployment: %w", err)
	}
	if !ownedByUID(existing, node.GetUID()) {
		return nil, fmt.Errorf(
			"direct device Deployment %s/%s is not owned by Node UID %s",
			existing.GetNamespace(), existing.GetName(), node.GetUID(),
		)
	}
	if directDeploymentConforms(existing, rendered) {
		return existing, nil
	}
	rendered.SetResourceVersion(existing.GetResourceVersion())
	if err = r.Client.Update(ctx, rendered); err != nil {
		return nil, &applyError{
			kind: applyKindDeployment, operation: "updating direct device Deployment", cause: err,
		}
	}

	return rendered, nil
}

// The object kinds whose apply failures are reported on the Node status. The diagnostic derives
// its reason from them as <kind>ApplyFailed / <kind>Invalid.
const (
	applyKindDeployment = "Deployment"
	applyKindService    = "Service"
	applyKindConfigMap  = "ConfigMap"
	applyKindSecret     = "Secret"
	applyKindClaim      = "PersistentVolumeClaim"
)

// applyError marks a failure to write one of a Node's objects to the cluster, so the reconciler
// can surface it on the Node status instead of only in the manager log. Without it the Node keeps
// whatever condition an earlier reconcile left, e.g. a stale PlanMissingInput, while its workload
// already runs -- for example when the cluster has no NodePort left for a LoadBalancer expose
// Service.
//
// kind is the Kubernetes Kind of the object that could not be applied; the diagnostic derives its
// reason from it (<kind>Invalid / <kind>ApplyFailed).
type applyError struct {
	kind      string
	operation string
	cause     error
}

// wrapApplyError marks a failure to apply one of a Node's objects. It returns nil for a nil cause
// so call sites stay one-liners.
//
// An error that is already an *applyError pass-through: the inner wrap names the object and its
// kind more precisely than an enclosing per-group operation would, and re-wrapping would repeat
// the Node name in the status message.
func wrapApplyError(
	node *clabernetesapisv1alpha1.Node,
	kind,
	operation string,
	cause error,
) error {
	if cause == nil {
		return nil
	}

	if applied, ok := errors.AsType[*applyError](cause); ok {
		return applied
	}

	return &applyError{
		kind:      kind,
		operation: fmt.Sprintf("%s of Node %q", operation, node.GetName()),
		cause:     cause,
	}
}

// wrapServiceApplyError marks a failure to create or update one of a Node's Services (fabric,
// alias, or expose).
func wrapServiceApplyError(
	node *clabernetesapisv1alpha1.Node,
	operation string,
	cause error,
) error {
	return wrapApplyError(node, applyKindService, operation, cause)
}

func (e *applyError) Error() string {
	return e.operation + ": " + e.cause.Error()
}

func (e *applyError) Unwrap() error {
	return e.cause
}

func directDeploymentConforms(existing, rendered *k8sappsv1.Deployment) bool {
	return existing != nil && rendered != nil &&
		apiquality.Semantic.DeepDerivative(rendered.Spec, existing.Spec) &&
		containsExpectedMetadata(existing.Labels, rendered.Labels) &&
		containsExpectedMetadata(existing.Annotations, rendered.Annotations) &&
		reflect.DeepEqual(existing.OwnerReferences, rendered.OwnerReferences)
}
