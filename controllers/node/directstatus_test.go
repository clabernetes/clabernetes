//nolint:gocyclo,testpackage // dense fixture-driven tests exercise one boundary end to end.
package node

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	clabernetesapisv1alpha1 "github.com/clabernetes/clabernetes/apis/v1alpha1"
	clabernetesconfig "github.com/clabernetes/clabernetes/config"
	clabernetesconstants "github.com/clabernetes/clabernetes/constants"
	clabernetesinternaldeviceplan "github.com/clabernetes/clabernetes/internal/deviceplan"
	clabernetesinternaldirectpod "github.com/clabernetes/clabernetes/internal/directpod"
	clabernetesinternalocimetadata "github.com/clabernetes/clabernetes/internal/ocimetadata"
	claberneteslogging "github.com/clabernetes/clabernetes/logging"
	k8sappsv1 "k8s.io/api/apps/v1"
	k8scorev1 "k8s.io/api/core/v1"
	apimachineryerrors "k8s.io/apimachinery/pkg/api/errors"
	apimachinerymeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apimachineryschema "k8s.io/apimachinery/pkg/runtime/schema"
	apimachinerytypes "k8s.io/apimachinery/pkg/types"
	apimachineryfield "k8s.io/apimachinery/pkg/util/validation/field"
	clientgoevents "k8s.io/client-go/tools/events"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestDirectConditionEventsRetainFailuresAndFinalReadiness(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{
		"PlanApplied", "PreparationCompleted", "ConnectivityReady", "PlanPending", "HelperPending",
	} {
		if reportDirectConditionEvent(metav1.Condition{Reason: reason}, nil) {
			t.Fatalf("intermediate progress %s emitted an Event", reason)
		}
	}
	for _, reason := range []string{
		"ContainersReady", "HelperNotReady", "DirectContainersNotReady", "PlanInputInvalid",
		"LinkLifecycleRestart", "DeviceStateResetAcknowledged",
	} {
		if !reportDirectConditionEvent(metav1.Condition{Reason: reason}, nil) {
			t.Fatalf("diagnostic %s was suppressed", reason)
		}
	}
	if !reportDirectConditionEvent(
		metav1.Condition{Reason: "PlanPending"},
		&metav1.Condition{Status: metav1.ConditionTrue},
	) {
		t.Fatal("a previously applied plan becoming pending must emit a diagnostic Event")
	}
	if !reportDirectConditionEvent(
		metav1.Condition{Reason: directPodPendingReason},
		&metav1.Condition{Status: metav1.ConditionTrue},
	) {
		t.Fatal("a disappeared ready Pod must emit a diagnostic Event")
	}
}

func TestReportDirectPreflightFailureStampsDeploymentApplyErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		cause      error
		wantReason string
	}{
		{
			name: "api server rejects the rendered deployment",
			cause: apimachineryerrors.NewInvalid(
				apimachineryschema.GroupKind{Group: "apps", Kind: "Deployment"},
				"panel",
				apimachineryfield.ErrorList{apimachineryfield.Invalid(
					apimachineryfield.NewPath("spec", "template", "spec", "containers").
						Index(0).Child("volumeMounts").Index(1).Child("mountPath"),
					"/etc/hosts",
					"must be unique",
				)},
			),
			wantReason: "DeploymentInvalid",
		},
		{
			name: "transient apply failure",
			cause: apimachineryerrors.NewServerTimeout(
				apimachineryschema.GroupResource{Group: "apps", Resource: "deployments"},
				"create",
				1,
			),
			wantReason: "DeploymentApplyFailed",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			scheme := nodeReconcileTestScheme(t)
			node := nodeReconcileTestNode()
			client := ctrlruntimefake.NewClientBuilder().WithScheme(scheme).
				WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).WithObjects(node).Build()
			reconciler := &Reconciler{Client: client, apiReader: client}

			err := reconciler.reportDirectPreflightFailure(
				context.Background(),
				node,
				&applyError{
					kind:      applyKindDeployment,
					operation: "creating direct device Deployment",
					cause:     test.cause,
				},
			)
			if err != nil {
				t.Fatalf("reportDirectPreflightFailure() error = %v", err)
			}

			stored := &clabernetesapisv1alpha1.Node{}
			if err = client.Get(
				context.Background(),
				ctrlruntimeclient.ObjectKeyFromObject(node),
				stored,
			); err != nil {
				t.Fatal(err)
			}

			condition := apimachinerymeta.FindStatusCondition(
				stored.Status.Conditions,
				clabernetesapisv1alpha1.NodeConditionPlanApplied,
			)
			if condition == nil || condition.Status != metav1.ConditionFalse ||
				condition.Reason != test.wantReason ||
				!strings.Contains(condition.Message, "creating direct device Deployment") ||
				!strings.Contains(condition.Message, "left unchanged") {
				t.Fatalf("PlanApplied condition = %#v, want reason %q", condition, test.wantReason)
			}

			if stored.Status.Readiness != clabernetesconstants.NodeStatusNotReady {
				t.Fatalf("readiness = %q, want %q",
					stored.Status.Readiness,
					clabernetesconstants.NodeStatusNotReady,
				)
			}
		})
	}
}

var (
	errNodePortRangeFull      = errors.New("failed to allocate a nodePort: range is full")
	errWorkspaceQuotaExceeded = errors.New("exceeded quota")
)

func TestReportDirectPreflightFailureStampsServiceApplyErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		cause      error
		wantReason string
	}{
		{
			name: "cluster has no NodePort left for the expose service",
			cause: apimachineryerrors.NewInternalError(
				errNodePortRangeFull,
			),
			wantReason: "ServiceApplyFailed",
		},
		{
			name: "api server rejects the rendered service",
			cause: apimachineryerrors.NewInvalid(
				apimachineryschema.GroupKind{Kind: "Service"},
				"leaf1",
				apimachineryfield.ErrorList{apimachineryfield.Invalid(
					apimachineryfield.NewPath("spec", "ports").Index(1).Child("port"),
					22,
					"must be unique",
				)},
			),
			wantReason: "ServiceInvalid",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			scheme := nodeReconcileTestScheme(t)
			node := nodeReconcileTestNode()
			// An earlier reconcile left a condition that no longer describes the Node; the
			// Service failure must replace it rather than leave it standing.
			apimachinerymeta.SetStatusCondition(&node.Status.Conditions, metav1.Condition{
				Type:    clabernetesapisv1alpha1.NodeConditionPlanApplied,
				Status:  metav1.ConditionFalse,
				Reason:  "PlanMissingInput",
				Message: "terminating Link has no accepted UID-bound endpoint inventory",
			})
			client := ctrlruntimefake.NewClientBuilder().WithScheme(scheme).
				WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).WithObjects(node).Build()
			reconciler := &Reconciler{Client: client, apiReader: client}

			serviceErr := wrapServiceApplyError(node, "reconciling expose Service", test.cause)
			if !errors.Is(serviceErr, test.cause) {
				t.Fatalf("applyError does not unwrap to its cause %v", test.cause)
			}

			err := reconciler.reportDirectPreflightFailure(context.Background(), node, serviceErr)
			if err != nil {
				t.Fatalf("reportDirectPreflightFailure() error = %v", err)
			}

			stored := &clabernetesapisv1alpha1.Node{}
			if err = client.Get(
				context.Background(),
				ctrlruntimeclient.ObjectKeyFromObject(node),
				stored,
			); err != nil {
				t.Fatal(err)
			}

			condition := apimachinerymeta.FindStatusCondition(
				stored.Status.Conditions,
				clabernetesapisv1alpha1.NodeConditionPlanApplied,
			)
			if condition == nil || condition.Status != metav1.ConditionFalse ||
				condition.Reason != test.wantReason ||
				!strings.Contains(condition.Message, "reconciling expose Service of Node") ||
				!strings.Contains(condition.Message, test.cause.Error()) ||
				!strings.Contains(condition.Message, "device Deployment was already applied") ||
				strings.Contains(condition.Message, "left unchanged") {
				t.Fatalf("PlanApplied condition = %#v, want reason %q", condition, test.wantReason)
			}
		})
	}
}

func TestDirectReconcileStampsServiceApplyFailureAfterDeploymentApply(t *testing.T) {
	tests := []struct {
		name string
		// fails reports whether creating the named Service fails.
		fails         func(node *clabernetesapisv1alpha1.Node, name string) bool
		wantOperation string
	}{
		{
			name: "fabric service",
			fails: func(node *clabernetesapisv1alpha1.Node, name string) bool {
				return name == FabricServiceName(node.GetName())
			},
			wantOperation: "reconciling fabric Service",
		},
		{
			name: "expose service",
			fails: func(node *clabernetesapisv1alpha1.Node, name string) bool {
				return name == node.GetName()
			},
			wantOperation: "reconciling expose Service",
		},
		{
			// The alias name must reach the status message: an operator needs it to find the
			// Service with kubectl.
			name: "alias service",
			fails: func(node *clabernetesapisv1alpha1.Node, name string) bool {
				return slices.Contains(node.Spec.Aliases, name)
			},
			wantOperation: `reconciling alias Service "alias-a"`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			testDirectReconcileServiceApplyFailure(t, test.fails, test.wantOperation)
		})
	}
}

func testDirectReconcileServiceApplyFailure(
	t *testing.T,
	fails func(node *clabernetesapisv1alpha1.Node, name string) bool,
	wantOperation string,
) {
	t.Helper()

	ctx := context.Background()
	node := planInputTestNode(
		"future-a",
		"uid-future-a",
		"future-kind-known-only-to-imported-package",
		"registry.example/device:1",
	)
	node.Spec.Aliases = []string{"alias-a"}

	scheme := plannerTestScheme(t)
	if err := k8sappsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	base := ctrlruntimefake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).WithObjects(node).Build()
	// The cluster has no NodePort left: every Service create fails, as the API server does.
	client := interceptor.NewClient(base, interceptor.Funcs{
		Create: func(
			ctx context.Context,
			c ctrlruntimeclient.WithWatch,
			obj ctrlruntimeclient.Object,
			opts ...ctrlruntimeclient.CreateOption,
		) error {
			if _, ok := obj.(*k8scorev1.Service); ok && fails(node, obj.GetName()) {
				return apimachineryerrors.NewInternalError(errNodePortRangeFull)
			}

			return c.Create(ctx, obj, opts...)
		},
	})
	reconciler := NewReconciler(
		&claberneteslogging.FakeInstance{}, client, client, "clabernetes",
		clabernetesconfig.GetFakeManager,
	)
	reconciler.DirectRuntimeImage = "example/c9s-manager@sha256:cccccccc"
	reconciler.DirectCompatibility = func() (clabernetesinternaldeviceplan.Compatibility, error) {
		return planInputTestCompatibility(), nil
	}
	reconciler.DirectPlatform = clabernetesinternalocimetadata.Platform{
		OS:           "linux",
		Architecture: "amd64",
	}
	reconciler.ImageMetadataResolver.Resolver = &fakeOCIMetadataResolver{
		result: &clabernetesinternalocimetadata.Metadata{
			SchemaVersion:   clabernetesinternalocimetadata.SchemaVersion,
			DigestReference: "registry.example/device@sha256:" + strings.Repeat("a", 64),
		},
	}
	reconciler.PlannerReconciler.ReadLogs = directTestWorkerLogs(t, base)

	var reconcileErr error

	for range 12 {
		if reconcileErr = reconciler.Reconcile(ctx, node); reconcileErr != nil {
			break
		}

		completeDirectTestWorkers(ctx, t, base, node.GetNamespace())
	}

	if _, ok := errors.AsType[*applyError](reconcileErr); !ok {
		t.Fatalf("Reconcile() error = %v, want an *applyError", reconcileErr)
	}

	// The Deployment was applied before the Service failed, which is what the status must say.
	if err := base.Get(
		ctx, ctrlruntimeclient.ObjectKeyFromObject(node), &k8sappsv1.Deployment{},
	); err != nil {
		t.Fatalf("Deployment was not applied before the Service failure: %v", err)
	}

	stored := &clabernetesapisv1alpha1.Node{}
	if err := base.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(node), stored); err != nil {
		t.Fatal(err)
	}

	condition := apimachinerymeta.FindStatusCondition(
		stored.Status.Conditions,
		clabernetesapisv1alpha1.NodeConditionPlanApplied,
	)
	if condition == nil || condition.Status != metav1.ConditionFalse ||
		condition.Reason != "ServiceApplyFailed" ||
		!strings.Contains(condition.Message, wantOperation) ||
		!strings.Contains(condition.Message, errNodePortRangeFull.Error()) ||
		!strings.Contains(condition.Message, "device Deployment was already applied") {
		t.Fatalf("PlanApplied condition = %#v, want ServiceApplyFailed", condition)
	}
}

// TestDirectReconcileStampsApplyFailureForEveryObjectKind fails the create of one object kind at
// a time on the reconcileDirect path. Every apply boundary must reach the Node status; a silent
// one leaves the Node at whatever condition an earlier reconcile wrote, with only the manager log
// explaining why the workload never converges.
func TestDirectReconcileStampsApplyFailureForEveryObjectKind(t *testing.T) {
	tests := []struct {
		name       string
		object     ctrlruntimeclient.Object
		matches    func(obj ctrlruntimeclient.Object) bool
		wantReason string
	}{
		{
			name:   "persistent volume claim",
			object: &k8scorev1.PersistentVolumeClaim{},
			matches: func(obj ctrlruntimeclient.Object) bool {
				// The claim is named after the Node.
				return obj.GetName() == "future-a"
			},
			wantReason: "PersistentVolumeClaimApplyFailed",
		},
		{
			name:   "plan ConfigMap",
			object: &k8scorev1.ConfigMap{},
			matches: func(obj ctrlruntimeclient.Object) bool {
				return strings.Contains(obj.GetName(), "-plan-") &&
					!strings.Contains(obj.GetName(), "-plan-input-")
			},
			wantReason: "ConfigMapApplyFailed",
		},
		{
			name:   "planner input ConfigMap",
			object: &k8scorev1.ConfigMap{},
			matches: func(obj ctrlruntimeclient.Object) bool {
				return strings.Contains(obj.GetName(), "-plan-input-")
			},
			wantReason: "ConfigMapApplyFailed",
		},
		{
			name:   "connectivity revision ConfigMap",
			object: &k8scorev1.ConfigMap{},
			matches: func(obj ctrlruntimeclient.Object) bool {
				return strings.Contains(obj.GetName(), "-connectivity-")
			},
			wantReason: "ConfigMapApplyFailed",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			testDirectReconcileObjectApplyFailure(t, test.object, test.matches, test.wantReason)
		})
	}
}

func testDirectReconcileObjectApplyFailure(
	t *testing.T,
	sample ctrlruntimeclient.Object,
	matches func(obj ctrlruntimeclient.Object) bool,
	wantReason string,
) {
	t.Helper()

	ctx := context.Background()
	node := planInputTestNode(
		"future-a",
		"uid-future-a",
		"future-kind-known-only-to-imported-package",
		"registry.example/device:1",
	)
	profile := &clabernetesapisv1alpha1.NodeProfile{
		ObjectMeta: metav1.ObjectMeta{
			Name: "persisted", Namespace: node.GetNamespace(), UID: "persisted-uid",
		},
		Spec: clabernetesapisv1alpha1.NodeProfileSpec{
			Deployment: &clabernetesapisv1alpha1.NodeProfileDeployment{
				Persistence: &clabernetesapisv1alpha1.Persistence{Enabled: true, ClaimSize: "1Gi"},
			},
		},
	}
	node.Spec.ProfileRef = &k8scorev1.LocalObjectReference{Name: profile.GetName()}

	scheme := plannerTestScheme(t)
	if err := k8sappsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	base := ctrlruntimefake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).
		WithObjects(node, profile).Build()
	client := interceptor.NewClient(base, interceptor.Funcs{
		Create: func(
			ctx context.Context,
			c ctrlruntimeclient.WithWatch,
			obj ctrlruntimeclient.Object,
			opts ...ctrlruntimeclient.CreateOption,
		) error {
			if reflect.TypeOf(obj) == reflect.TypeOf(sample) && matches(obj) {
				return apimachineryerrors.NewInternalError(errWorkspaceQuotaExceeded)
			}

			return c.Create(ctx, obj, opts...)
		},
	})
	reconciler := NewReconciler(
		&claberneteslogging.FakeInstance{}, client, client, "clabernetes",
		clabernetesconfig.GetFakeManager,
	)
	reconciler.DirectRuntimeImage = "example/c9s-manager@sha256:cccccccc"
	reconciler.DirectCompatibility = func() (clabernetesinternaldeviceplan.Compatibility, error) {
		return planInputTestCompatibility(), nil
	}
	reconciler.DirectPlatform = clabernetesinternalocimetadata.Platform{
		OS:           "linux",
		Architecture: "amd64",
	}
	reconciler.ImageMetadataResolver.Resolver = &fakeOCIMetadataResolver{
		result: &clabernetesinternalocimetadata.Metadata{
			SchemaVersion:   clabernetesinternalocimetadata.SchemaVersion,
			DigestReference: "registry.example/device@sha256:" + strings.Repeat("a", 64),
		},
	}
	reconciler.PlannerReconciler.ReadLogs = directTestWorkerLogs(t, base)

	var reconcileErr error

	for range 12 {
		if reconcileErr = reconciler.Reconcile(ctx, node); reconcileErr != nil {
			break
		}

		completeDirectTestWorkers(ctx, t, base, node.GetNamespace())
	}

	if _, ok := errors.AsType[*applyError](reconcileErr); !ok {
		t.Fatalf("Reconcile() error = %v, want an *applyError", reconcileErr)
	}

	stored := &clabernetesapisv1alpha1.Node{}
	if err := base.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(node), stored); err != nil {
		t.Fatal(err)
	}

	condition := apimachinerymeta.FindStatusCondition(
		stored.Status.Conditions,
		clabernetesapisv1alpha1.NodeConditionPlanApplied,
	)
	if condition == nil || condition.Status != metav1.ConditionFalse ||
		condition.Reason != wantReason ||
		!strings.Contains(condition.Message, errWorkspaceQuotaExceeded.Error()) ||
		!strings.Contains(condition.Message, "left unchanged") {
		t.Fatalf("PlanApplied condition = %#v, want reason %q", condition, wantReason)
	}

	if stored.Status.Readiness != clabernetesconstants.NodeStatusNotReady {
		t.Fatalf("readiness = %q, want %q",
			stored.Status.Readiness, clabernetesconstants.NodeStatusNotReady)
	}
}

func TestReportDirectPreflightFailureStampsImagePullSecretErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		cause      error
		wantReason string
	}{
		{
			name: "referenced pull secret does not exist",
			cause: apimachineryerrors.NewNotFound(
				apimachineryschema.GroupResource{Resource: "secrets"},
				"regcred",
			),
			wantReason: "ImagePullSecretMissing",
		},
		{
			name: "referenced pull secret cannot be read",
			cause: apimachineryerrors.NewForbidden(
				apimachineryschema.GroupResource{Resource: "secrets"},
				"regcred",
				nil,
			),
			wantReason: "ImagePullSecretUnreadable",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			scheme := nodeReconcileTestScheme(t)
			node := nodeReconcileTestNode()
			client := ctrlruntimefake.NewClientBuilder().WithScheme(scheme).
				WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).WithObjects(node).Build()
			reconciler := &Reconciler{Client: client, apiReader: client}

			err := reconciler.reportDirectPreflightFailure(
				context.Background(),
				node,
				&imagePullSecretError{namespace: "lab", name: "regcred", cause: test.cause},
			)
			if err != nil {
				t.Fatalf("reportDirectPreflightFailure() error = %v", err)
			}

			stored := &clabernetesapisv1alpha1.Node{}
			if err = client.Get(
				context.Background(),
				ctrlruntimeclient.ObjectKeyFromObject(node),
				stored,
			); err != nil {
				t.Fatal(err)
			}

			condition := apimachinerymeta.FindStatusCondition(
				stored.Status.Conditions,
				clabernetesapisv1alpha1.NodeConditionPlanApplied,
			)
			if condition == nil || condition.Status != metav1.ConditionFalse ||
				condition.Reason != test.wantReason ||
				!strings.Contains(condition.Message, "lab/regcred") {
				t.Fatalf("PlanApplied condition = %#v, want reason %q", condition, test.wantReason)
			}
		})
	}
}

func TestInvalidateStaleDirectStatusesMarksReadyGroupPending(t *testing.T) {
	t.Parallel()

	primary := nodeReconcileTestNode()
	primary.Generation = 4
	secondary := nodeReconcileTestNode().DeepCopy()
	secondary.SetName("secondary")
	secondary.SetUID("secondary-uid")
	secondary.Generation = 7

	readyConditions := func(generation int64) []metav1.Condition {
		return []metav1.Condition{
			{
				Type:   clabernetesapisv1alpha1.NodeConditionPlanApplied,
				Status: metav1.ConditionTrue, ObservedGeneration: generation,
			},
			{
				Type:   clabernetesapisv1alpha1.NodeConditionPrepared,
				Status: metav1.ConditionTrue, ObservedGeneration: generation,
			},
			{
				Type:   clabernetesapisv1alpha1.NodeConditionConnectivityReady,
				Status: metav1.ConditionTrue, ObservedGeneration: generation,
			},
			{
				Type:   clabernetesapisv1alpha1.NodeConditionContainersReady,
				Status: metav1.ConditionTrue, ObservedGeneration: generation,
			},
			{
				Type:   clabernetesapisv1alpha1.NodeConditionLinkLifecycleAction,
				Status: metav1.ConditionTrue, ObservedGeneration: generation,
			},
		}
	}

	primary.Status = clabernetesapisv1alpha1.NodeStatus{
		Readiness:  clabernetesconstants.NodeStatusReady,
		PlanDigest: "old-plan",
		Conditions: readyConditions(primary.Generation),
		DirectContainers: []clabernetesapisv1alpha1.NodeDirectContainerStatus{{
			ID: "old-container", Name: "old-container", Ready: true,
		}},
	}
	secondary.Status = clabernetesapisv1alpha1.NodeStatus{
		Readiness:  clabernetesconstants.NodeStatusReady,
		PlanDigest: "old-plan",
		Conditions: readyConditions(secondary.Generation - 1),
	}

	scheme := nodeReconcileTestScheme(t)
	client := ctrlruntimefake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).
		WithObjects(primary, secondary).
		Build()
	reconciler := &Reconciler{Client: client, apiReader: client}

	if err := reconciler.invalidateStaleDirectStatuses(
		context.Background(),
		[]string{primary.GetName(), secondary.GetName()},
		map[string]*clabernetesapisv1alpha1.Node{
			primary.GetName():   primary,
			secondary.GetName(): secondary,
		},
	); err != nil {
		t.Fatal(err)
	}

	for _, node := range []*clabernetesapisv1alpha1.Node{primary, secondary} {
		stored := &clabernetesapisv1alpha1.Node{}
		if err := client.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(node), stored); err != nil {
			t.Fatal(err)
		}

		if stored.Status.Readiness != clabernetesconstants.NodeStatusNotReady ||
			stored.Status.PlanDigest != "old-plan" {
			t.Fatalf("pending status = %#v", stored.Status)
		}

		planApplied := apimachinerymeta.FindStatusCondition(
			stored.Status.Conditions,
			clabernetesapisv1alpha1.NodeConditionPlanApplied,
		)
		if planApplied == nil || planApplied.Status != metav1.ConditionFalse ||
			planApplied.Reason != directPlanPendingReason ||
			planApplied.ObservedGeneration != node.GetGeneration() {
			t.Fatalf("pending PlanApplied condition = %#v", planApplied)
		}

		for _, conditionType := range []string{
			clabernetesapisv1alpha1.NodeConditionPrepared,
			clabernetesapisv1alpha1.NodeConditionConnectivityReady,
			clabernetesapisv1alpha1.NodeConditionContainersReady,
		} {
			condition := apimachinerymeta.FindStatusCondition(
				stored.Status.Conditions,
				conditionType,
			)
			if condition == nil || condition.Status != metav1.ConditionUnknown ||
				condition.Reason != directPlanPendingReason ||
				condition.ObservedGeneration != node.GetGeneration() {
				t.Fatalf("pending %s condition = %#v", conditionType, condition)
			}
		}

		if apimachinerymeta.FindStatusCondition(
			stored.Status.Conditions,
			clabernetesapisv1alpha1.NodeConditionLinkLifecycleAction,
		) != nil {
			t.Fatal("pending status retained the old link lifecycle condition")
		}
	}
}

func TestReconcileInvalidatesReadyStatusBeforeDirectPlanning(t *testing.T) {
	t.Parallel()

	node := nodeReconcileTestNode()
	node.Generation = 2
	node.Status.Readiness = clabernetesconstants.NodeStatusReady
	node.Status.Conditions = []metav1.Condition{{
		Type:   clabernetesapisv1alpha1.NodeConditionPlanApplied,
		Status: metav1.ConditionTrue, ObservedGeneration: 1,
	}}

	scheme := nodeReconcileTestScheme(t)
	client := ctrlruntimefake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).
		WithObjects(node).
		Build()
	reconciler := &Reconciler{Client: client, apiReader: client}

	if err := reconciler.Reconcile(context.Background(), node); err == nil {
		t.Fatal("Reconcile() succeeded without a configured direct runtime")
	}

	stored := &clabernetesapisv1alpha1.Node{}
	if err := client.Get(
		context.Background(),
		ctrlruntimeclient.ObjectKeyFromObject(node),
		stored,
	); err != nil {
		t.Fatal(err)
	}

	condition := apimachinerymeta.FindStatusCondition(
		stored.Status.Conditions,
		clabernetesapisv1alpha1.NodeConditionPlanApplied,
	)
	if stored.Status.Readiness != clabernetesconstants.NodeStatusNotReady ||
		condition == nil || condition.Status != metav1.ConditionFalse ||
		condition.Reason != directPlanPendingReason ||
		condition.ObservedGeneration != node.GetGeneration() {
		t.Fatalf("pre-planning status = %#v", stored.Status)
	}
}

func TestReconcileSecondaryInvalidatesPrimaryGroupStatus(t *testing.T) {
	t.Parallel()

	primary := nodeReconcileTestNode()
	primary.Generation = 1
	primary.Status.Readiness = clabernetesconstants.NodeStatusReady
	primary.Status.Conditions = []metav1.Condition{{
		Type:               clabernetesapisv1alpha1.NodeConditionPlanApplied,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: primary.GetGeneration(),
	}}

	secondary := nodeReconcileTestNode().DeepCopy()
	secondary.SetName("secondary")
	secondary.SetUID("secondary-uid")
	secondary.Generation = 2
	secondary.Spec.NetworkMode = "container:" + primary.GetName()
	secondary.Status.Readiness = clabernetesconstants.NodeStatusReady
	secondary.Status.Conditions = []metav1.Condition{{
		Type:               clabernetesapisv1alpha1.NodeConditionPlanApplied,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: secondary.GetGeneration() - 1,
	}}

	scheme := nodeReconcileTestScheme(t)
	client := ctrlruntimefake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).
		WithObjects(primary, secondary).
		Build()
	reconciler := NewReconciler(
		&claberneteslogging.FakeInstance{},
		client,
		client,
		"clabernetes",
		clabernetesconfig.GetFakeManager,
	)
	reconciler.DirectRuntimeImage = "example/c9s-manager:1"

	if err := reconciler.Reconcile(context.Background(), secondary); err != nil {
		t.Fatal(err)
	}

	stored := &clabernetesapisv1alpha1.Node{}
	if err := client.Get(
		context.Background(),
		ctrlruntimeclient.ObjectKeyFromObject(primary),
		stored,
	); err != nil {
		t.Fatal(err)
	}

	condition := apimachinerymeta.FindStatusCondition(
		stored.Status.Conditions,
		clabernetesapisv1alpha1.NodeConditionPlanApplied,
	)
	if stored.Status.Readiness != clabernetesconstants.NodeStatusNotReady ||
		condition == nil || condition.Status != metav1.ConditionFalse ||
		condition.Reason != directPlanPendingReason ||
		condition.ObservedGeneration != primary.GetGeneration() {
		t.Fatalf("primary group status = %#v", stored.Status)
	}
}

func TestMarkDirectStatusesPendingForExternalEvent(t *testing.T) {
	t.Parallel()

	primary := nodeReconcileTestNode()
	primary.Generation = 1
	primary.Status.Readiness = clabernetesconstants.NodeStatusReady
	primary.Status.Conditions = []metav1.Condition{{
		Type:               clabernetesapisv1alpha1.NodeConditionPlanApplied,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: primary.GetGeneration(),
	}}

	secondary := nodeReconcileTestNode().DeepCopy()
	secondary.SetName("secondary")
	secondary.SetUID("secondary-uid")
	secondary.Generation = 2
	secondary.Spec.NetworkMode = "container:" + primary.GetName()
	secondary.Status.Readiness = clabernetesconstants.NodeStatusReady
	secondary.Status.Conditions = []metav1.Condition{{
		Type:               clabernetesapisv1alpha1.NodeConditionPlanApplied,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: secondary.GetGeneration(),
	}}

	scheme := nodeReconcileTestScheme(t)
	client := ctrlruntimefake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).
		WithObjects(primary, secondary).
		Build()
	reconciler := &Reconciler{Client: client, apiReader: client}

	if err := reconciler.markDirectStatusesPendingForNodes(
		context.Background(),
		primary.GetNamespace(),
		[]string{secondary.GetName()},
	); err != nil {
		t.Fatal(err)
	}

	for _, node := range []*clabernetesapisv1alpha1.Node{primary, secondary} {
		stored := &clabernetesapisv1alpha1.Node{}
		if err := client.Get(
			context.Background(),
			ctrlruntimeclient.ObjectKeyFromObject(node),
			stored,
		); err != nil {
			t.Fatal(err)
		}

		condition := apimachinerymeta.FindStatusCondition(
			stored.Status.Conditions,
			clabernetesapisv1alpha1.NodeConditionPlanApplied,
		)
		if stored.Status.Readiness != clabernetesconstants.NodeStatusNotReady ||
			condition == nil || condition.Status != metav1.ConditionFalse ||
			condition.Reason != directPlanPendingReason {
			t.Fatalf("external event status for %q = %#v", node.GetName(), stored.Status)
		}
	}
}

func TestUpdateDirectStatusesUsesCurrentPlanPodAndKubernetesContainerState(t *testing.T) {
	ctx := context.Background()
	node := planInputTestNode(
		"future-a",
		"uid-future-a",
		"kind-known-only-to-imported-package",
		"registry.example/device:1",
	)
	plan := directStatusTestPlan(node)
	plan.Management = []clabernetesinternaldeviceplan.ManagementPlan{{
		ID: "management/" + string(node.GetUID()), NodeID: string(node.GetUID()),
		InterfaceName: "package-mgmt", IPv4: "192.0.2.10/24", IPv4Gateway: "192.0.2.1",
	}}

	planDigest, err := plan.Digest()
	if err != nil {
		t.Fatal(err)
	}

	selector := map[string]string{"direct-status-test": node.GetName()}
	deployment := &k8sappsv1.Deployment{Spec: k8sappsv1.DeploymentSpec{
		Selector: &metav1.LabelSelector{MatchLabels: selector},
		Template: k8scorev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
				clabernetesinternaldirectpod.PlanDigestAnnotation: planDigest,
				clabernetesinternaldirectpod.LinkLifecycleModeAnnotation: string(
					clabernetesinternaldeviceplan.LinkApplyRestart,
				),
				clabernetesinternaldirectpod.LinkLifecyclePlanDigestAnnotation: planDigest,
			}},
		},
	}}
	containerID := plan.Nodes[0].ContainerIDs[0]
	pod := &k8scorev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "future-a-current", Namespace: node.GetNamespace(), Labels: selector,
			Annotations: map[string]string{
				clabernetesinternaldirectpod.PlanDigestAnnotation: planDigest,
				clabernetesinternaldirectpod.NodeUIDAnnotation:    string(node.GetUID()),
			},
		},
		Status: k8scorev1.PodStatus{
			InitContainerStatuses: []k8scorev1.ContainerStatus{
				{
					Name: clabernetesinternaldirectpod.PreparationContainerName,
					State: k8scorev1.ContainerState{Terminated: &k8scorev1.ContainerStateTerminated{
						ExitCode: 0,
					}},
				},
				{
					Name: clabernetesinternaldirectpod.ConnectivityContainerName, Ready: true,
					State: k8scorev1.ContainerState{Running: &k8scorev1.ContainerStateRunning{}},
				},
			},
			ContainerStatuses: []k8scorev1.ContainerStatus{{
				Name: clabernetesinternaldirectpod.ApplicationContainerName(
					containerID,
				), Ready: true,
				State:   k8scorev1.ContainerState{Running: &k8scorev1.ContainerStateRunning{}},
				ImageID: "containerd://registry.example/device@" + plan.Containers[0].ImageDigest,
			}},
		},
	}
	scheme := plannerTestScheme(t)
	client := ctrlruntimefake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).WithObjects(node, pod).Build()
	reconciler := NewReconciler(
		&claberneteslogging.FakeInstance{}, client, client, "clabernetes",
		clabernetesconfig.GetFakeManager,
	)
	eventRecorder := clientgoevents.NewFakeRecorder(16)

	reconciler.EventRecorder = eventRecorder
	if err = reconciler.updateDirectStatuses(
		ctx,
		node,
		plan,
		deployment,
		[]string{node.GetName()},
		map[string]*clabernetesapisv1alpha1.Node{node.GetName(): node},
		map[string]*clabernetesapisv1alpha1.NodeExposedPorts{},
		&ResolvedProfile{},
		"",
	); err != nil {
		t.Fatal(err)
	}

	actual := &clabernetesapisv1alpha1.Node{}
	if err = client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(node), actual); err != nil {
		t.Fatal(err)
	}

	if actual.Status.Readiness != clabernetesconstants.NodeStatusReady ||
		actual.Status.PlanDigest != planDigest || len(actual.Status.DirectContainers) != 1 ||
		actual.Status.DirectManagement == nil ||
		actual.Status.DirectManagement.InterfaceName != "package-mgmt" ||
		actual.Status.DirectManagement.IPv4 != "192.0.2.10/24" {
		t.Fatalf("direct Node status = %#v", actual.Status)
	}

	observation := actual.Status.DirectContainers[0]
	if observation.ID != containerID || !observation.Ready || observation.State != "running" {
		t.Fatalf("direct container observation = %#v", observation)
	}

	for _, conditionType := range []string{
		clabernetesapisv1alpha1.NodeConditionPlanApplied,
		clabernetesapisv1alpha1.NodeConditionPrepared,
		clabernetesapisv1alpha1.NodeConditionConnectivityReady,
		clabernetesapisv1alpha1.NodeConditionContainersReady,
		clabernetesapisv1alpha1.NodeConditionLinkLifecycleAction,
	} {
		condition := apimachinerymeta.FindStatusCondition(actual.Status.Conditions, conditionType)
		if condition == nil || condition.Status != metav1.ConditionTrue {
			t.Fatalf("condition %q = %#v, want True", conditionType, condition)
		}
	}

	initialEvents := drainDirectStatusEvents(eventRecorder)
	if !slices.ContainsFunc(initialEvents, func(event string) bool {
		return strings.Contains(event, "Normal ContainersReady") &&
			strings.Contains(event, "Node \"future-a\"") && strings.Contains(event, planDigest)
	}) {
		t.Fatalf("initial direct status events = %#v", initialEvents)
	}

	if !slices.ContainsFunc(initialEvents, func(event string) bool {
		return strings.Contains(event, "Normal LinkRestart") &&
			strings.Contains(event, "Restart Link lifecycle action selected") &&
			strings.Contains(event, planDigest)
	}) {
		t.Fatalf("initial Link lifecycle events = %#v", initialEvents)
	}

	currentPod := &k8scorev1.Pod{}
	if err = client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(pod), currentPod); err != nil {
		t.Fatal(err)
	}

	currentPod.Status.InitContainerStatuses[1].Ready = false
	if err = client.Status().Update(ctx, currentPod); err != nil {
		t.Fatal(err)
	}

	if err = reconciler.updateDirectStatuses(
		ctx,
		node,
		plan,
		deployment,
		[]string{node.GetName()},
		map[string]*clabernetesapisv1alpha1.Node{node.GetName(): node},
		map[string]*clabernetesapisv1alpha1.NodeExposedPorts{},
		&ResolvedProfile{},
		"",
	); err != nil {
		t.Fatal(err)
	}

	if err = client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(node), actual); err != nil {
		t.Fatal(err)
	}

	containersCondition := apimachinerymeta.FindStatusCondition(
		actual.Status.Conditions,
		clabernetesapisv1alpha1.NodeConditionContainersReady,
	)

	connectivityCondition := apimachinerymeta.FindStatusCondition(
		actual.Status.Conditions,
		clabernetesapisv1alpha1.NodeConditionConnectivityReady,
	)
	if actual.Status.Readiness != clabernetesconstants.NodeStatusNotReady ||
		containersCondition == nil || containersCondition.Status != metav1.ConditionTrue ||
		connectivityCondition == nil || connectivityCondition.Status != metav1.ConditionFalse {
		t.Fatalf("independent helper/container status = %#v", actual.Status)
	}

	drainDirectStatusEvents(eventRecorder)

	currentPod.Status.InitContainerStatuses[1].Ready = true

	currentPod.Status.ContainerStatuses[0].ImageID = "containerd://registry.example/device@sha256:" + strings.Repeat(
		"c",
		64,
	)
	if err = client.Status().Update(ctx, currentPod); err != nil {
		t.Fatal(err)
	}

	if err = reconciler.updateDirectStatuses(
		ctx,
		node,
		plan,
		deployment,
		[]string{node.GetName()},
		map[string]*clabernetesapisv1alpha1.Node{node.GetName(): node},
		map[string]*clabernetesapisv1alpha1.NodeExposedPorts{},
		&ResolvedProfile{},
		"",
	); err != nil {
		t.Fatal(err)
	}

	if err = client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(node), actual); err != nil {
		t.Fatal(err)
	}

	runtimeCondition := apimachinerymeta.FindStatusCondition(
		actual.Status.Conditions,
		clabernetesapisv1alpha1.NodeConditionContainersReady,
	)
	if actual.Status.Readiness != clabernetesconstants.NodeStatusNotReady ||
		runtimeCondition == nil || runtimeCondition.Status != metav1.ConditionFalse ||
		!strings.Contains(runtimeCondition.Message, "image identity differs") {
		t.Fatalf("digest-drift status = %#v", actual.Status)
	}

	driftEvents := drainDirectStatusEvents(eventRecorder)
	if !slices.ContainsFunc(driftEvents, func(event string) bool {
		return strings.Contains(event, "Warning DirectContainersNotReady") &&
			strings.Contains(event, planDigest) &&
			strings.Contains(
				event,
				clabernetesinternaldirectpod.ApplicationContainerName(containerID),
			)
	}) {
		t.Fatalf("digest-drift direct status events = %#v", driftEvents)
	}

	if err = reconciler.updateDirectStatuses(
		ctx,
		node,
		plan,
		deployment,
		[]string{node.GetName()},
		map[string]*clabernetesapisv1alpha1.Node{node.GetName(): node},
		map[string]*clabernetesapisv1alpha1.NodeExposedPorts{},
		&ResolvedProfile{},
		"",
	); err != nil {
		t.Fatal(err)
	}

	if repeatedEvents := drainDirectStatusEvents(eventRecorder); len(repeatedEvents) != 0 {
		t.Fatalf("unchanged direct status emitted events = %#v", repeatedEvents)
	}
}

func TestUpdateDirectStatusesReportsSelectedLinkLifecycleMode(t *testing.T) {
	for _, mode := range []clabernetesinternaldeviceplan.LinkApplyMode{
		clabernetesinternaldeviceplan.LinkApplyLive,
		clabernetesinternaldeviceplan.LinkApplyRestart,
		clabernetesinternaldeviceplan.LinkApplyRecreate,
	} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := context.Background()
			node := planInputTestNode(
				"future-"+strings.ToLower(string(mode)),
				apimachinerytypes.UID("uid-"+strings.ToLower(string(mode))),
				"kind-known-only-to-imported-package",
				"registry.example/device:1",
			)
			plan := directStatusTestPlan(node)

			planDigest, err := plan.Digest()
			if err != nil {
				t.Fatal(err)
			}

			selector := map[string]string{"direct-status-test": node.GetName()}
			deployment := &k8sappsv1.Deployment{Spec: k8sappsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: selector},
				Template: k8scorev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						clabernetesinternaldirectpod.PlanDigestAnnotation: planDigest,
					},
				}},
			}}
			scheme := plannerTestScheme(t)
			client := ctrlruntimefake.NewClientBuilder().WithScheme(scheme).
				WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).WithObjects(node).Build()
			reconciler := NewReconciler(
				&claberneteslogging.FakeInstance{}, client, client, "clabernetes",
				clabernetesconfig.GetFakeManager,
			)
			eventRecorder := clientgoevents.NewFakeRecorder(16)

			reconciler.EventRecorder = eventRecorder
			if err = reconciler.updateDirectStatuses(
				ctx,
				node,
				plan,
				deployment,
				[]string{node.GetName()},
				map[string]*clabernetesapisv1alpha1.Node{node.GetName(): node},
				map[string]*clabernetesapisv1alpha1.NodeExposedPorts{},
				&ResolvedProfile{},
				mode,
			); err != nil {
				t.Fatal(err)
			}

			actual := &clabernetesapisv1alpha1.Node{}
			if err = client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(node), actual); err != nil {
				t.Fatal(err)
			}

			condition := apimachinerymeta.FindStatusCondition(
				actual.Status.Conditions,
				clabernetesapisv1alpha1.NodeConditionLinkLifecycleAction,
			)

			wantReason := "Link" + string(mode)
			if condition == nil || condition.Status != metav1.ConditionTrue ||
				condition.Reason != wantReason ||
				!strings.Contains(
					condition.Message,
					string(mode)+" Link lifecycle action selected",
				) ||
				!strings.Contains(condition.Message, "selected") ||
				!strings.Contains(condition.Message, planDigest) {
				t.Fatalf("%s lifecycle condition = %#v", mode, condition)
			}

			events := drainDirectStatusEvents(eventRecorder)
			if !slices.ContainsFunc(events, func(event string) bool {
				return strings.Contains(event, "Normal "+wantReason) &&
					strings.Contains(event, planDigest)
			}) {
				t.Fatalf("%s lifecycle events = %#v", mode, events)
			}
		})
	}
}

func TestDirectImageDigestMatchesRejectsMaterialDrift(t *testing.T) {
	expected := "sha256:" + strings.Repeat("a", 64)

	known, matches := directImageDigestMatches(
		expected,
		"cri-o://sha256:"+strings.Repeat("b", 64),
	)
	if !known || matches {
		t.Fatalf("directImageDigestMatches() = (%t, %t), want (true, false)", known, matches)
	}

	known, matches = directImageDigestMatches(
		expected,
		"docker-pullable://registry.example/device@"+expected,
	)
	if !known || !matches {
		t.Fatalf("matching directImageDigestMatches() = (%t, %t)", known, matches)
	}
}

func TestDirectContainerObservationsSelectOnlyRequestedLogicalNodeContainers(t *testing.T) {
	t.Parallel()

	primary := clabernetesinternaldeviceplan.NodePlan{
		ID: "node-a", Name: "device-a", Kind: "package-kind",
		ContainerIDs:          []string{"node-a/root", "node-a/line-card"},
		ReadinessContainerIDs: []string{"node-a/root", "node-a/line-card"},
	}
	secondary := clabernetesinternaldeviceplan.NodePlan{
		ID: "node-b", Name: "device-b", Kind: "future-package-kind",
		ContainerIDs:          []string{"node-b/root"},
		ReadinessContainerIDs: []string{"node-b/root"},
	}
	plans := map[string]clabernetesinternaldeviceplan.ContainerPlan{
		"node-a/root": {
			ID: "node-a/root", NodeID: "node-a", NamespaceOwnerID: "node-a/root",
		},
		"node-a/line-card": {
			ID: "node-a/line-card", NodeID: "node-a", ComponentID: "line-card-1",
			NamespaceOwnerID: "node-a/root",
		},
		"node-b/root": {
			ID: "node-b/root", NodeID: "node-b", NamespaceOwnerID: "node-a/root",
		},
	}
	statuses := map[string]k8scorev1.ContainerStatus{}

	for id := range plans {
		name := clabernetesinternaldirectpod.ApplicationContainerName(id)
		statuses[name] = k8scorev1.ContainerStatus{
			Name: name, Ready: true,
			State: k8scorev1.ContainerState{Running: &k8scorev1.ContainerStateRunning{}},
		}
	}

	primaryTargets, primaryReady, _, err := observeDirectContainers(
		primary,
		plans,
		statuses,
		nil,
		true,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !primaryReady || len(primaryTargets) != 2 ||
		primaryTargets[0].Name != clabernetesinternaldirectpod.ApplicationContainerName(
			"node-a/line-card",
		) ||
		primaryTargets[0].ComponentID != "line-card-1" ||
		primaryTargets[1].Name != clabernetesinternaldirectpod.ApplicationContainerName(
			"node-a/root",
		) {
		t.Fatalf("primary/component kubectl targets = %#v", primaryTargets)
	}

	secondaryTargets, secondaryReady, _, err := observeDirectContainers(
		secondary,
		plans,
		statuses,
		nil,
		true,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !secondaryReady || len(secondaryTargets) != 1 ||
		secondaryTargets[0].Name != clabernetesinternaldirectpod.ApplicationContainerName(
			"node-b/root",
		) {
		t.Fatalf("grouped secondary kubectl targets = %#v", secondaryTargets)
	}
}

func directStatusTestPlan(node *clabernetesapisv1alpha1.Node) clabernetesinternaldeviceplan.Plan {
	containerID := string(node.GetUID()) + "/primary"

	return clabernetesinternaldeviceplan.Plan{
		SchemaVersion: clabernetesinternaldeviceplan.SchemaVersion,
		Compatibility: planInputTestCompatibility(),
		InputDigest:   "sha256:" + strings.Repeat("b", 64),
		Planner: clabernetesinternaldeviceplan.PlannerIdentity{
			Name: "clabernetes", Revision: "direct-status-test",
		},
		Nodes: []clabernetesinternaldeviceplan.NodePlan{{
			ID: string(node.GetUID()), Name: node.GetName(), Kind: node.Spec.Kind,
			ContainerIDs: []string{containerID}, ReadinessContainerIDs: []string{containerID},
		}},
		Containers: []clabernetesinternaldeviceplan.ContainerPlan{{
			ID: containerID, NodeID: string(node.GetUID()), NamespaceOwnerID: containerID,
			Image: node.Spec.Image, ImageDigest: "sha256:" + strings.Repeat("a", 64), Required: true,
		}},
	}
}

func drainDirectStatusEvents(recorder *clientgoevents.FakeRecorder) []string {
	result := []string{}

	for {
		select {
		case event := <-recorder.Events:
			result = append(result, event)
		default:
			return result
		}
	}
}

func TestObserveDirectContainersAcceptsIndexDigestWhenSpecIsPinned(t *testing.T) {
	t.Parallel()

	planned := clabernetesinternaldeviceplan.ContainerPlan{
		ID: "node-a/primary", NodeID: "node-a",
		Image:       "example/device:1",
		ImageDigest: "sha256:" + strings.Repeat("a", 64),
	}
	logical := clabernetesinternaldeviceplan.NodePlan{
		ID: "node-a", Name: "router",
		ContainerIDs:          []string{"node-a/primary"},
		ReadinessContainerIDs: []string{"node-a/primary"},
	}
	name := clabernetesinternaldirectpod.ApplicationContainerName("node-a/primary")
	statuses := map[string]k8scorev1.ContainerStatus{
		name: {
			Name: name, Ready: true,
			State: k8scorev1.ContainerState{Running: &k8scorev1.ContainerStateRunning{}},
			// containerd reports the OCI index digest when its cache was populated via a tag
			// pull; the digest-pinned spec reference remains the authoritative identity.
			ImageID: "example/device@sha256:" + strings.Repeat("b", 64),
		},
	}
	plans := map[string]clabernetesinternaldeviceplan.ContainerPlan{planned.ID: planned}

	_, ready, _, err := observeDirectContainers(
		logical,
		plans,
		statuses,
		map[string]string{name: "example/device@sha256:" + strings.Repeat("a", 64)},
		true,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !ready {
		t.Fatal("digest-pinned spec was overruled by the runtime-reported index digest")
	}

	// Without the pinned spec reference, a mismatched runtime identity still fails closed.
	_, unpinnedReady, _, err := observeDirectContainers(
		logical,
		plans,
		statuses,
		map[string]string{name: "example/device:1"},
		true,
	)
	if err != nil {
		t.Fatal(err)
	}

	if unpinnedReady {
		t.Fatal("mismatched runtime identity was accepted without a pinned spec reference")
	}
}

func TestReportDirectPreflightFailureStampsPlanArtifactErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		err        error
		wantReason string
	}{
		{
			name: "plan artifact carries a sensitive value",
			err: fmt.Errorf(
				"%w: plan input contains a sensitive value",
				ErrInvalidPlanArtifact,
			),
			wantReason: "PlanRejected",
		},
		{
			name: "planner input is oversized",
			err: fmt.Errorf(
				"%w: input size 9 is outside 1..4 bytes",
				ErrInvalidPlannerInput,
			),
			wantReason: "PlanRejected",
		},
		{
			name:       "foreign object at the plan name",
			err:        fmt.Errorf("%w lab/router-plan-0123456789ab", ErrPlanArtifactConflict),
			wantReason: "PlanArtifactConflict",
		},
		{
			name: "foreign object at the worker output name",
			err: fmt.Errorf(
				"%w: record is not a framed worker output",
				ErrWorkerOutputConflict,
			),
			wantReason: "PlanArtifactConflict",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			scheme := nodeReconcileTestScheme(t)
			node := nodeReconcileTestNode()
			client := ctrlruntimefake.NewClientBuilder().WithScheme(scheme).
				WithStatusSubresource(&clabernetesapisv1alpha1.Node{}).WithObjects(node).Build()
			reconciler := &Reconciler{Client: client, apiReader: client}

			if err := reconciler.reportDirectPreflightFailure(
				context.Background(),
				node,
				test.err,
			); err != nil {
				t.Fatalf("reportDirectPreflightFailure() error = %v", err)
			}

			stored := &clabernetesapisv1alpha1.Node{}
			if err := client.Get(
				context.Background(),
				ctrlruntimeclient.ObjectKeyFromObject(node),
				stored,
			); err != nil {
				t.Fatal(err)
			}

			condition := apimachinerymeta.FindStatusCondition(
				stored.Status.Conditions,
				clabernetesapisv1alpha1.NodeConditionPlanApplied,
			)
			if condition == nil || condition.Status != metav1.ConditionFalse ||
				condition.Reason != test.wantReason ||
				!strings.Contains(condition.Message, test.err.Error()) ||
				!strings.Contains(condition.Message, "left unchanged") {
				t.Fatalf("PlanApplied condition = %#v, want reason %q", condition, test.wantReason)
			}

			if stored.Status.Readiness != clabernetesconstants.NodeStatusNotReady {
				t.Fatalf("readiness = %q, want %q",
					stored.Status.Readiness,
					clabernetesconstants.NodeStatusNotReady,
				)
			}
		})
	}
}
