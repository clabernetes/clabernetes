package testhelper

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	k8scorev1 "k8s.io/api/core/v1"
)

// DefaultDeviceContainerAnnotation mirrors directpod.KubectlDefaultContainerAnnotation without
// making this public test helper depend on an internal package.
const DefaultDeviceContainerAnnotation = "kubectl.kubernetes.io/default-container"

const (
	// directDeviceContainerWait bounds how long a caller waits for a workload to have a live
	// Pod carrying its primary device container annotation.
	directDeviceContainerWait = 2 * time.Minute
	podsResource              = "pods"
)

// DirectDeviceContainerName resolves the primary direct device container of one logical Node's
// workload so tests can exec against the actual device process. A workload may briefly have no
// live Pod, for example while the controller replaces it, so this waits for a live Pod instead
// of reading whichever Pod happens to be listed first.
func DirectDeviceContainerName(t *testing.T, namespace, workload string) string {
	t.Helper()

	packageDeadline, _ := t.Deadline()
	ctx, cancel := context.WithDeadline(
		t.Context(), waitDeadline(time.Now(), packageDeadline, directDeviceContainerWait),
	)
	defer cancel()

	command := []string{
		kubectl,
		"get",
		podsResource,
		"--namespace",
		namespace,
		"--selector",
		"c9s.run/direct-workload=" + workload,
		"-o",
		"json",
	}

	var lastProblem string

	for ctx.Err() == nil {
		output, err := boundedCommandOutput(ctx, kubectlAttemptTimeout, command)
		if err == nil {
			var pods k8scorev1.PodList
			if err = json.Unmarshal(output, &pods); err == nil {
				if containerName, ok := primaryDeviceContainer(&pods); ok {
					return containerName
				}

				lastProblem = fmt.Sprintf(
					"no live Pod carries the %q annotation",
					DefaultDeviceContainerAnnotation,
				)
			}
		}

		if err != nil {
			lastProblem = err.Error()
		}

		timer := time.NewTimer(kubectlPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}

	if lastProblem == "" {
		lastProblem = ctx.Err().Error()
	}

	t.Fatalf(
		"workload %q has no primary direct device container: %s",
		workload,
		lastProblem,
	)

	return ""
}

// primaryDeviceContainer returns the device container annotation of the first Pod that is not
// being deleted and carries it. Terminating Pods and Pods still missing the annotation are
// skipped so a replacement Pod is not mistaken for an empty workload.
func primaryDeviceContainer(pods *k8scorev1.PodList) (string, bool) {
	for index := range pods.Items {
		pod := &pods.Items[index]
		if pod.DeletionTimestamp != nil {
			continue
		}

		containerName := strings.TrimSpace(pod.Annotations[DefaultDeviceContainerAnnotation])
		if containerName != "" {
			return containerName, true
		}
	}

	return "", false
}
