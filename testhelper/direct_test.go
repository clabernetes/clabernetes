//nolint:testpackage // Exercise the Pod selection that keeps the e2e helper from racing replacements.
package testhelper

import (
	"testing"

	k8scorev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPrimaryDeviceContainerSkipsTerminatingAndUnannotatedPods(t *testing.T) {
	t.Parallel()

	now := metav1.Now()
	pods := &k8scorev1.PodList{Items: []k8scorev1.Pod{
		{
			ObjectMeta: metav1.ObjectMeta{
				DeletionTimestamp: &now,
				Annotations: map[string]string{
					DefaultDeviceContainerAnnotation: "terminating",
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "starting"},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					DefaultDeviceContainerAnnotation: "live",
				},
			},
		},
	}}

	containerName, ok := primaryDeviceContainer(pods)
	if !ok || containerName != "live" {
		t.Fatalf("primary device container = %q, %t; want %q, true", containerName, ok, "live")
	}
}

func TestPrimaryDeviceContainerWithoutLiveAnnotatedPod(t *testing.T) {
	t.Parallel()

	now := metav1.Now()
	pods := &k8scorev1.PodList{Items: []k8scorev1.Pod{
		{
			ObjectMeta: metav1.ObjectMeta{
				DeletionTimestamp: &now,
				Annotations: map[string]string{
					DefaultDeviceContainerAnnotation: "terminating",
				},
			},
		},
	}}

	if containerName, ok := primaryDeviceContainer(pods); ok || containerName != "" {
		t.Fatalf("primary device container = %q, %t; want empty, false", containerName, ok)
	}
}
