package node_test

import (
	"reflect"
	"testing"

	clabernetesapisv1alpha1 "github.com/clabernetes/clabernetes/apis/v1alpha1"
	clabernetesconfig "github.com/clabernetes/clabernetes/config"
	clabernetescontrollersnode "github.com/clabernetes/clabernetes/controllers/node"
	k8scorev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apimachinerytypes "k8s.io/apimachinery/pkg/types"
)

func testProfileNode(name string, nodeLabels map[string]string) *clabernetesapisv1alpha1.Node {
	node := &clabernetesapisv1alpha1.Node{}
	node.Name = name
	node.Namespace = "clabernetes"
	node.Labels = nodeLabels

	return node
}

func testNodeProfile(
	name string,
	mutate func(spec *clabernetesapisv1alpha1.NodeProfileSpec),
) *clabernetesapisv1alpha1.NodeProfile {
	profile := &clabernetesapisv1alpha1.NodeProfile{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  "clabernetes",
			UID:        apimachinerytypes.UID(name + "-uid"),
			Generation: 7,
		},
	}

	if mutate != nil {
		mutate(&profile.Spec)
	}

	return profile
}

func TestResolveProfileNetworkIsolation(t *testing.T) {
	t.Parallel()

	ixiaNode := func() *clabernetesapisv1alpha1.Node {
		node := testProfileNode("ixia", nil)
		node.Spec.Kind = "keysight_ixia-c-one"

		return node
	}
	linuxNode := func() *clabernetesapisv1alpha1.Node {
		node := testProfileNode("linux", nil)
		node.Spec.Kind = "linux"

		return node
	}
	enabled := true
	disabled := false
	profileWithIsolation := func(value *bool) *clabernetesapisv1alpha1.NodeProfile {
		return testNodeProfile("isolation", func(spec *clabernetesapisv1alpha1.NodeProfileSpec) {
			spec.Deployment = &clabernetesapisv1alpha1.NodeProfileDeployment{
				NetworkIsolation: value,
			}
		})
	}

	tests := []struct {
		name     string
		node     *clabernetesapisv1alpha1.Node
		profile  *clabernetesapisv1alpha1.NodeProfile
		expected bool
	}{
		{
			name:     "ixia kind without profile defaults to enabled",
			node:     ixiaNode(),
			expected: true,
		},
		{
			name:     "ixia kind with omitted profile value defaults to enabled",
			node:     ixiaNode(),
			profile:  profileWithIsolation(nil),
			expected: true,
		},
		{
			name:     "explicit false overrides ixia default",
			node:     ixiaNode(),
			profile:  profileWithIsolation(&disabled),
			expected: false,
		},
		{
			name:     "linux kind defaults to disabled",
			node:     linuxNode(),
			expected: false,
		},
		{
			name:     "explicit true applies to any kind",
			node:     linuxNode(),
			profile:  profileWithIsolation(&enabled),
			expected: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			resolved, err := clabernetescontrollersnode.ResolveProfile(
				test.node,
				test.profile,
				clabernetesconfig.GetFakeManager,
			)
			if err != nil {
				t.Fatal(err)
			}

			if resolved.NetworkIsolation != test.expected {
				t.Fatalf(
					"network isolation = %t, want %t",
					resolved.NetworkIsolation,
					test.expected,
				)
			}
		})
	}
}

func TestResolveProfileDefaults(t *testing.T) {
	resolved, err := clabernetescontrollersnode.ResolveProfile(
		testProfileNode("srl1", nil),
		nil,
		clabernetesconfig.GetFakeManager,
	)
	if err != nil {
		t.Fatalf("unexpected error: %s", err)
	}

	if resolved.AppliedProfile != nil {
		t.Fatalf("expected no applied NodeProfile, got %+v", resolved.AppliedProfile)
	}

	if resolved.ExposeType != "LoadBalancer" {
		t.Fatalf("expected default expose type LoadBalancer, got %q", resolved.ExposeType)
	}
}

func TestResolveProfileExposeTypes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		profile  *clabernetesapisv1alpha1.NodeProfile
		expected string
	}{
		{name: "built-in default", expected: "LoadBalancer"},
		{
			name:     "omitted profile value",
			profile:  testNodeProfile("omitted", nil),
			expected: "LoadBalancer",
		},
		{name: "load balancer", expected: "LoadBalancer"},
		{name: "cluster ip", expected: "ClusterIP"},
		{name: "headless", expected: "Headless"},
		{name: "node port", expected: "NodePort"},
		{name: "none", expected: "None"},
	}

	for index := 2; index < len(tests); index++ {
		tests[index].profile = testNodeProfile(tests[index].name, func(
			spec *clabernetesapisv1alpha1.NodeProfileSpec,
		) {
			spec.Expose = &clabernetesapisv1alpha1.NodeProfileExpose{
				ExposeType: tests[index].expected,
			}
		})
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			resolved, err := clabernetescontrollersnode.ResolveProfile(
				testProfileNode("srl1", nil),
				test.profile,
				clabernetesconfig.GetFakeManager,
			)
			if err != nil {
				t.Fatal(err)
			}

			if resolved.ExposeType != test.expected {
				t.Fatalf("expose type = %q, want %q", resolved.ExposeType, test.expected)
			}
		})
	}
}

func TestResolveExplicitNodeProfile(t *testing.T) {
	profile := testNodeProfile(
		"custom",
		func(spec *clabernetesapisv1alpha1.NodeProfileSpec) {
			spec.Deployment = &clabernetesapisv1alpha1.NodeProfileDeployment{
				Persistence: &clabernetesapisv1alpha1.Persistence{
					Enabled: true, ClaimSize: "10Gi",
				},
			}
			spec.ImagePull = &clabernetesapisv1alpha1.NodeProfileImagePull{
				Policy: string(k8scorev1.PullNever),
			}
			spec.Expose = &clabernetesapisv1alpha1.NodeProfileExpose{
				DisableAutoExpose: new(true),
			}
		},
	)

	resolved, err := clabernetescontrollersnode.ResolveProfile(
		testProfileNode("srl1", map[string]string{"ignored": "label"}),
		profile,
		clabernetesconfig.GetFakeManager,
	)
	if err != nil {
		t.Fatalf("unexpected error: %s", err)
	}

	if resolved.AppliedProfile == nil ||
		resolved.AppliedProfile.Name != profile.GetName() ||
		resolved.AppliedProfile.UID != profile.GetUID() ||
		resolved.AppliedProfile.Generation != profile.GetGeneration() {
		t.Fatalf(
			"expected applied profile identity from %q, got %+v",
			profile.GetName(),
			resolved.AppliedProfile,
		)
	}

	if !resolved.Persistence.Enabled || resolved.Persistence.ClaimSize != "10Gi" ||
		resolved.ImagePullPolicy != string(k8scorev1.PullNever) {
		t.Fatalf("expected direct workload overrides, got %+v", resolved)
	}

	if !resolved.DisableAutoExpose {
		t.Fatal("expected explicit expose override")
	}
}

func TestResolveProfilePreservesExplicitEmptyValues(t *testing.T) {
	profile := testNodeProfile(
		"empty-values",
		func(spec *clabernetesapisv1alpha1.NodeProfileSpec) {
			spec.ImagePull = &clabernetesapisv1alpha1.NodeProfileImagePull{
				PullSecrets: []string{},
			}
			spec.Scheduling = &clabernetesapisv1alpha1.Scheduling{
				NodeSelector: map[string]string{},
				Tolerations:  []k8scorev1.Toleration{},
				Affinity:     &k8scorev1.Affinity{},
			}
		},
	)
	getter := func() clabernetesconfig.Manager {
		return clabernetesconfig.NewFakeManager(
			clabernetesconfig.WithImagePullSecrets([]string{"global-registry"}),
		)
	}

	resolved, err := clabernetescontrollersnode.ResolveProfile(
		testProfileNode("srl1", nil),
		profile,
		getter,
	)
	if err != nil {
		t.Fatalf("unexpected error: %s", err)
	}

	if resolved.PullSecrets == nil || resolved.NodeSelector == nil || resolved.Tolerations == nil {
		t.Fatalf("expected explicit empty collections to remain non-nil, got %+v", resolved)
	}

	if len(resolved.PullSecrets) != 0 {
		t.Fatalf("expected profile to clear global pull Secrets, got %+v", resolved.PullSecrets)
	}

	if resolved.Affinity == nil {
		t.Fatal("expected explicit empty affinity to remain non-nil")
	}
}

func TestResolveProfileDeepCopiesAffinity(t *testing.T) {
	affinity := &k8scorev1.Affinity{
		NodeAffinity: &k8scorev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &k8scorev1.NodeSelector{
				NodeSelectorTerms: []k8scorev1.NodeSelectorTerm{{
					MatchExpressions: []k8scorev1.NodeSelectorRequirement{{
						Key:      "topology.kubernetes.io/zone",
						Operator: k8scorev1.NodeSelectorOpIn,
						Values:   []string{"zone-a"},
					}},
				}},
			},
		},
	}
	profile := testNodeProfile(
		"affinity",
		func(spec *clabernetesapisv1alpha1.NodeProfileSpec) {
			spec.Scheduling = &clabernetesapisv1alpha1.Scheduling{Affinity: affinity}
		},
	)

	resolved, err := clabernetescontrollersnode.ResolveProfile(
		testProfileNode("srl1", nil),
		profile,
		clabernetesconfig.GetFakeManager,
	)
	if err != nil {
		t.Fatalf("unexpected error: %s", err)
	}

	if !reflect.DeepEqual(resolved.Affinity, affinity) {
		t.Fatalf(
			"resolved affinity differs from profile: got %+v, want %+v",
			resolved.Affinity,
			affinity,
		)
	}

	affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].
		MatchExpressions[0].Values[0] = "zone-b"

	if resolved.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.
		NodeSelectorTerms[0].MatchExpressions[0].Values[0] != "zone-a" {
		t.Fatal("resolved affinity shares mutable state with the NodeProfile")
	}
}
