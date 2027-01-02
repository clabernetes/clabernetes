package direct_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	clabernetestesthelper "github.com/clabernetes/clabernetes/testhelper"
)

const (
	directNodeReadyTimeout = 12 * time.Minute
	directPollInterval     = 5 * time.Second
)

func TestMain(m *testing.M) {
	clabernetestesthelper.Flags()

	os.Exit(m.Run())
}

// TestNodeLinkDirect exercises the primary api without any Topology object against the direct
// device runtime: hand written Node, Link, and NodeProfile objects must yield device Pods
// whose application container is the actual device image, planning worker artifacts must be
// collected once their records are persisted, and a link rewire that the plan declares live
// must be applied without rolling the device Pods.
//
//nolint:gocyclo // one real-device flow covers address lifecycles and rewiring.
func TestNodeLinkDirect(t *testing.T) {
	t.Parallel()

	testName := "topology-direct"

	namespace := clabernetestesthelper.NewTestNamespace(testName)

	clabernetestesthelper.KubectlCreateNamespace(t, namespace)

	defer func() {
		if t.Failed() {
			clabernetestesthelper.DumpNamespaceDiagnostics(t, namespace)
		}

		if !*clabernetestesthelper.SkipCleanup {
			t.Logf("deleting namespace %q used in test %q", namespace, testName)
			clabernetestesthelper.KubectlDeleteNamespace(t, namespace)
		}
	}()

	clabernetestesthelper.KubectlFileOp(
		t,
		clabernetestesthelper.Apply,
		namespace,
		"test-fixtures/10-apply.yaml",
	)

	nodeNames := []string{"srl1", "srl2"}
	for _, nodeName := range nodeNames {
		waitForDirectNodeReady(t, namespace, nodeName)
	}

	initialPods := map[string]devicePodObservation{}

	for _, nodeName := range nodeNames {
		observation := observeDevicePod(t, namespace, nodeName)
		if !strings.Contains(observation.image, "srlinux") {
			t.Fatalf(
				"device container for %q runs %q, want the actual device image",
				nodeName,
				observation.image,
			)
		}

		initialPods[nodeName] = observation
	}

	// Startup-config templating consumes nested config vars through the imported SR Linux
	// preparation and post-deploy lifecycle, not just during planning.
	waitForDeviceCommand(
		t,
		namespace,
		initialPods["srl1"],
		[]string{"sr_cli", "info from running /system information location"},
		"config-vars-rendered-srl1",
	)

	management := poolMixedManagementAddresses(t, namespace, len(nodeNames))
	for index, nodeName := range nodeNames {
		peerName := nodeNames[(index+1)%len(nodeNames)]
		waitForDeviceCommand(t, namespace, initialPods[nodeName], []string{
			"ip", "netns", "exec", "srbase-mgmt", "ping", "-4", "-c", "2", "-W", "2",
			management[peerName],
		}, " 0% packet loss")
	}

	waitForSRLAddress := func(device devicePodObservation, address string) {
		t.Helper()
		waitForDeviceCommand(
			t,
			namespace,
			device,
			[]string{"ip", "netns", "exec", "srbase-default", "ip", "-br", "addr", "show"},
			address,
		)
	}
	assertSRLAddressAbsent := func(device devicePodObservation, address string) {
		t.Helper()
		deviceCommand(t, namespace, device, []string{
			"sh", "-c",
			"! ip netns exec srbase-default ip -br addr show | grep -F '" + address + "'",
		})
	}

	// Link endpoint addresses flow into the imported kind's default post-deploy configuration.
	waitForSRLAddress(initialPods["srl1"], "192.168.0.1/29")
	waitForSRLAddress(initialPods["srl1"], "2001:db8:168::/127")

	// Dataplane across the Link: fabric transports terminate in the worker host namespace, so
	// the wire works even though SR Linux takes ownership of the Pod's primary interface.
	waitForDeviceCommand(
		t,
		namespace,
		initialPods["srl1"],
		[]string{
			"ip",
			"netns",
			"exec",
			"srbase-default",
			"ping",
			"-c",
			"2",
			"-W",
			"2",
			"192.168.0.2",
		},
		" 0% packet loss",
	)

	waitForDeviceCommand(
		t,
		namespace,
		initialPods["srl1"],
		[]string{
			"ip", "netns", "exec", "srbase-default", "ping", "-6", "-c", "2", "-W", "2",
			"2001:db8:168::1",
		},
		" 0% packet loss",
	)

	waitForWorkerArtifactCollection(t, namespace)

	// A one-sided address edit recreates only the owning Node. The unchanged peer stays in the
	// same connected subnet, proving that its running device and address are untouched.
	initialDigest := nodePlanDigest(t, namespace, "srl1")
	clabernetestesthelper.KubectlFileOp(
		t,
		clabernetestesthelper.Apply,
		namespace,
		"test-fixtures/15-one-sided-address.yaml",
	)
	waitForPlanDigestChange(t, namespace, "srl1", initialDigest)
	for _, nodeName := range nodeNames {
		waitForDirectNodeReady(t, namespace, nodeName)
	}

	oneSidedPods := map[string]devicePodObservation{}
	for _, nodeName := range nodeNames {
		oneSidedPods[nodeName] = observeDevicePod(t, namespace, nodeName)
	}
	if oneSidedPods["srl1"].podName == initialPods["srl1"].podName {
		t.Fatal("one-sided address edit retained srl1's device Pod, want recreation")
	}
	if oneSidedPods["srl2"].podName != initialPods["srl2"].podName {
		t.Fatal("one-sided address edit unnecessarily recreated unchanged srl2")
	}
	waitForSRLAddress(oneSidedPods["srl1"], "192.168.0.3/29")
	waitForSRLAddress(oneSidedPods["srl2"], "192.168.0.2/29")
	assertSRLAddressAbsent(oneSidedPods["srl1"], "192.168.0.1/29")
	waitForDeviceCommand(
		t,
		namespace,
		oneSidedPods["srl1"],
		[]string{
			"ip", "netns", "exec", "srbase-default", "ping", "-c", "2", "-W", "2",
			"192.168.0.2",
		},
		" 0% packet loss",
	)

	// Editing both endpoints recreates both Nodes and replaces both address families.
	oneSidedDigests := map[string]string{}
	for _, nodeName := range nodeNames {
		oneSidedDigests[nodeName] = nodePlanDigest(t, namespace, nodeName)
	}
	clabernetestesthelper.KubectlFileOp(
		t,
		clabernetestesthelper.Apply,
		namespace,
		"test-fixtures/16-two-sided-address.yaml",
	)
	for _, nodeName := range nodeNames {
		waitForPlanDigestChange(t, namespace, nodeName, oneSidedDigests[nodeName])
		waitForDirectNodeReady(t, namespace, nodeName)
	}

	twoSidedPods := map[string]devicePodObservation{}
	expectedAddresses := map[string][2]string{
		"srl1": {"192.168.2.0/31", "2001:db8:200::/127"},
		"srl2": {"192.168.2.1/31", "2001:db8:200::1/127"},
	}
	for _, nodeName := range nodeNames {
		twoSidedPods[nodeName] = observeDevicePod(t, namespace, nodeName)
		if twoSidedPods[nodeName].podName == oneSidedPods[nodeName].podName {
			t.Fatalf("two-sided address edit retained %s's device Pod, want recreation", nodeName)
		}
		for _, address := range expectedAddresses[nodeName] {
			waitForSRLAddress(twoSidedPods[nodeName], address)
		}
	}
	assertSRLAddressAbsent(twoSidedPods["srl1"], "192.168.0.3/29")
	assertSRLAddressAbsent(twoSidedPods["srl2"], "192.168.0.2/29")
	waitForDeviceCommand(
		t,
		namespace,
		twoSidedPods["srl1"],
		[]string{
			"ip", "netns", "exec", "srbase-default", "ping", "-c", "2", "-W", "2",
			"192.168.2.1",
		},
		" 0% packet loss",
	)
	waitForDeviceCommand(
		t,
		namespace,
		twoSidedPods["srl1"],
		[]string{
			"ip", "netns", "exec", "srbase-default", "ping", "-6", "-c", "2", "-W", "2",
			"2001:db8:200::1",
		},
		" 0% packet loss",
	)

	waitForWorkerArtifactCollection(t, namespace)

	initialDigest = nodePlanDigest(t, namespace, "srl1")

	clabernetestesthelper.KubectlFileOp(
		t,
		clabernetestesthelper.Apply,
		namespace,
		"test-fixtures/20-apply.yaml",
	)

	waitForPlanDigestChange(t, namespace, "srl1", initialDigest)

	for _, nodeName := range nodeNames {
		waitForDirectNodeReady(t, namespace, nodeName)
	}

	for _, nodeName := range nodeNames {
		observation := observeDevicePod(t, namespace, nodeName)
		if observation.podName != twoSidedPods[nodeName].podName {
			t.Fatalf(
				"link rewire rolled device Pod for %q: %q -> %q, want a live update",
				nodeName,
				twoSidedPods[nodeName].podName,
				observation.podName,
			)
		}
	}

	waitForWorkerArtifactCollection(t, namespace)
}

type devicePodObservation struct {
	podName       string
	containerName string
	image         string
}

// TestLinuxDataplaneDirect proves generic dataplane across a direct cross-Pod Link: two
// linux-kind devices address their link interfaces through imported exec intent and must reach
// each other across the fabric wire from inside the actual device containers, at the full
// advertised interface MTU, with carrier propagating across the wire for both the graceful
// interface-down case and the endpoint-loss case.
func TestLinuxDataplaneDirect(t *testing.T) {
	t.Parallel()

	testName := "topology-direct-linux"

	namespace := clabernetestesthelper.NewTestNamespace(testName)

	clabernetestesthelper.KubectlCreateNamespace(t, namespace)

	defer func() {
		if t.Failed() {
			clabernetestesthelper.DumpNamespaceDiagnostics(t, namespace)
		}

		if !*clabernetestesthelper.SkipCleanup {
			t.Logf("deleting namespace %q used in test %q", namespace, testName)
			clabernetestesthelper.KubectlDeleteNamespace(t, namespace)
		}
	}()

	clabernetestesthelper.KubectlFileOp(
		t,
		clabernetestesthelper.Apply,
		namespace,
		"test-fixtures/30-linux-dataplane.yaml",
	)

	for _, nodeName := range []string{"lin1", "lin2"} {
		waitForDirectNodeReady(t, namespace, nodeName)
	}

	device := observeDevicePod(t, namespace, "lin1")
	management := poolMixedManagementAddresses(t, namespace, 2)
	for source, destination := range map[string]string{"lin1": "lin2", "lin2": "lin1"} {
		waitForDeviceCommand(t, namespace, observeDevicePod(t, namespace, source),
			[]string{"ping", "-4", "-c", "2", "-W", "2", management[destination]},
			" 0% packet loss")
	}
	waitForDeviceCommand(
		t,
		namespace,
		device,
		[]string{"ping", "-c", "2", "-W", "2", "192.168.1.1"},
		" 0% packet loss",
	)

	// The advertised interface MTU must be carryable end to end: a don't-fragment ping filling
	// the advertised MTU exactly would black-hole if the transport carried less than the
	// device-facing interface claims. With the wire fragmenting to the underlay, this proves
	// the containerlab-default 9500 crossing the kind cluster's 1500-byte Pod network.
	linkMTU := deviceInterfaceMTU(t, namespace, device, "eth1")
	waitForDeviceCommand(
		t,
		namespace,
		device,
		[]string{
			"ping",
			"-M", "do",
			"-s", strconv.Itoa(linkMTU - 28),
			"-c", "2",
			"-W", "2",
			"192.168.1.1",
		},
		" 0% packet loss",
	)

	peer := observeDevicePod(t, namespace, "lin2")

	// VLAN transparency: kernel-tagged frames must cross the wire with their tags intact --
	// the kernel RX path strips the outer tag into skb metadata before the wire's capture
	// runs, so this black-holes unless the capture reinserts it. A single 802.1Q tag must
	// carry the full link MTU; stacked 802.1Q (QinQ) shares the one-tag headroom budget most
	// physical NICs reserve, so its full-MTU proof rides 4 bytes below the parent MTU.
	for index, endpoint := range []devicePodObservation{device, peer} {
		host := strconv.Itoa(index)

		deviceCommand(t, namespace, endpoint,
			[]string{
				"ip", "link", "add", "link", "eth1", "name", "eth1.100",
				"type", "vlan", "id", "100",
			})
		deviceCommand(t, namespace, endpoint,
			[]string{"ip", "addr", "add", "192.168.100." + host + "/31", "dev", "eth1.100"})
		deviceCommand(t, namespace, endpoint, []string{"ip", "link", "set", "eth1.100", "up"})
		deviceCommand(t, namespace, endpoint,
			[]string{
				"ip", "link", "add", "link", "eth1.100", "name", "eth1.100.200",
				"type", "vlan", "id", "200",
			})
		deviceCommand(t, namespace, endpoint,
			[]string{"ip", "addr", "add", "192.168.200." + host + "/31", "dev", "eth1.100.200"})
		deviceCommand(t, namespace, endpoint, []string{"ip", "link", "set", "eth1.100.200", "up"})
	}

	waitForDeviceCommand(
		t,
		namespace,
		device,
		[]string{
			"ping",
			"-M", "do",
			"-s", strconv.Itoa(linkMTU - 28),
			"-c", "2",
			"-W", "2",
			"192.168.100.1",
		},
		" 0% packet loss",
	)

	waitForDeviceCommand(
		t,
		namespace,
		device,
		[]string{
			"ping",
			"-M", "do",
			"-s", strconv.Itoa(linkMTU - 28 - 4),
			"-c", "2",
			"-W", "2",
			"192.168.200.1",
		},
		" 0% packet loss",
	)

	// Graceful carrier propagation: taking one device leg down must show as loss of carrier on
	// the peer device's interface, which itself stays administratively up -- and recovery must
	// follow the same path.
	deviceCommand(t, namespace, device, []string{"ip", "link", "set", "eth1", "down"})

	waitForDeviceCommand(
		t,
		namespace,
		peer,
		[]string{"ip", "link", "show", "eth1"},
		"NO-CARRIER",
	)

	deviceCommand(t, namespace, device, []string{"ip", "link", "set", "eth1", "up"})

	waitForDeviceCommand(
		t,
		namespace,
		peer,
		[]string{"ip", "link", "show", "eth1"},
		"state UP",
	)

	waitForDeviceCommand(
		t,
		namespace,
		peer,
		[]string{"ping", "-c", "2", "-W", "2", "192.168.1.0"},
		" 0% packet loss",
	)

	// Crash carrier propagation: killing one endpoint Pod outright must take the peer's
	// interface carrier-down within the wire's liveness bound. The carrier loss is transient
	// -- the replacement Pod restores it within seconds -- so a sub-second watcher inside the
	// peer container must already be sampling when the Pod dies; polled execs would race the
	// recovery.
	carrierWatch := startDeviceCarrierWatch(t, namespace, peer, "eth1")

	clabernetestesthelper.Execute(
		t,
		exec.CommandContext( //nolint:gosec // kubectl arguments are test-controlled.
			t.Context(),
			"kubectl",
			"delete", "pod", "--namespace", namespace, device.podName, "--wait=false",
		),
	)

	if output := carrierWatch(); !strings.Contains(output, "WIRE-CARRIER-LOST") {
		t.Fatalf("peer never observed carrier loss after endpoint Pod death: %s", output)
	}

	waitForDirectNodeReady(t, namespace, "lin1")

	waitForDeviceCommand(
		t,
		namespace,
		peer,
		[]string{"ip", "link", "show", "eth1"},
		"state UP",
	)

	waitForDeviceCommand(
		t,
		namespace,
		peer,
		[]string{"ping", "-c", "2", "-W", "2", "192.168.1.0"},
		" 0% packet loss",
	)

	waitForWorkerArtifactCollection(t, namespace)
}

// startDeviceCarrierWatch subscribes to netlink link events inside the device container. The
// readiness handshake ensures deletion cannot outrun the subscription, and event delivery avoids
// missing a carrier-down interval between polling samples. The returned function waits for the
// verdict: WIRE-CARRIER-LOST or WIRE-CARRIER-HELD after the two-minute watch window.
func startDeviceCarrierWatch(
	t *testing.T,
	namespace string,
	device devicePodObservation,
	interfaceName string,
) func() string {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	cmd := exec.CommandContext( //nolint:gosec
		ctx,
		"kubectl",
		"exec", "--namespace", namespace, device.podName, "-c", device.containerName,
		"--",
		"sh", "-c", "echo WIRE-WATCH-READY; exec ip monitor link dev "+interfaceName,
	)

	streamReader, streamWriter := io.Pipe()
	cmd.Stdout = streamWriter
	cmd.Stderr = streamWriter

	if err := cmd.Start(); err != nil {
		t.Fatalf("starting carrier watch in %q: %v", device.podName, err)
	}

	reader := bufio.NewReader(streamReader)
	var output strings.Builder
	line, err := reader.ReadString('\n')
	output.WriteString(line)
	if err != nil || strings.TrimSpace(line) != "WIRE-WATCH-READY" {
		cancel()
		_ = cmd.Wait()
		t.Fatalf(
			"carrier watch in %q did not become ready: %v: %s",
			device.podName,
			err,
			output.String(),
		)
	}

	return func() string {
		verdict := "WIRE-CARRIER-HELD"
		for {
			line, readErr := reader.ReadString('\n')
			output.WriteString(line)
			if strings.Contains(line, "NO-CARRIER") {
				verdict = "WIRE-CARRIER-LOST"

				break
			}
			if readErr != nil {
				break
			}
		}
		output.WriteString(verdict + "\n")
		// Nothing reads the pipe past this point: close it, or Wait blocks on the goroutine
		// copying later events into it.
		_ = streamReader.Close()
		cancel()
		if waitErr := cmd.Wait(); waitErr != nil && ctx.Err() == nil {
			t.Logf("carrier watch in %q exited with %v", device.podName, waitErr)
		}

		return output.String()
	}
}

// deviceCommand execs one command inside the device container and fails the test on error.
func deviceCommand(
	t *testing.T,
	namespace string,
	device devicePodObservation,
	command []string,
) {
	t.Helper()

	arguments := append(
		[]string{
			"exec", "--namespace", namespace, device.podName, "-c", device.containerName,
			"--",
		},
		command...,
	)

	clabernetestesthelper.Execute(
		t,
		exec.CommandContext(t.Context(), "kubectl", arguments...), //nolint:gosec
	)
}

// deviceInterfaceMTU reads one interface MTU from inside the device container.
func deviceInterfaceMTU(
	t *testing.T,
	namespace string,
	device devicePodObservation,
	interfaceName string,
) int {
	t.Helper()

	cmd := exec.CommandContext( //nolint:gosec
		t.Context(),
		"kubectl",
		"exec", "--namespace", namespace, device.podName, "-c", device.containerName,
		"--",
		"cat", "/sys/class/net/"+interfaceName+"/mtu",
	)

	output := clabernetestesthelper.Execute(t, cmd)

	mtu, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil || mtu <= 0 {
		t.Fatalf(
			"device %q interface %q MTU is unreadable: %q",
			device.podName,
			interfaceName,
			output,
		)
	}

	return mtu
}

// waitForDeviceCommand execs a command inside the device container until its combined output
// contains the expected substring or the deadline passes.
func waitForDeviceCommand(
	t *testing.T,
	namespace string,
	device devicePodObservation,
	command []string,
	expect string,
) {
	t.Helper()

	arguments := append(
		[]string{
			"exec", "--namespace", namespace, device.podName, "-c", device.containerName,
			"--",
		},
		command...,
	)
	clabernetestesthelper.KubectlWaitForOutput(t, directNodeReadyTimeout, arguments, expect)
}

func waitForDirectNodeReady(t *testing.T, namespace, nodeName string) {
	t.Helper()

	clabernetestesthelper.KubectlWaitForOutput(
		t,
		directNodeReadyTimeout,
		[]string{
			"wait", "node.c9s.run/" + nodeName, "--namespace", namespace,
			"--for=jsonpath={.status.readiness}=ready", "--timeout=25s",
		},
		"",
	)
}

func nodePlanDigest(t *testing.T, namespace, nodeName string) string {
	t.Helper()

	cmd := exec.CommandContext( //nolint:gosec
		t.Context(),
		"kubectl",
		"get",
		"node.c9s.run",
		nodeName,
		"--namespace",
		namespace,
		"-o",
		"jsonpath={.status.planDigest}",
	)

	return strings.TrimSpace(string(clabernetestesthelper.Execute(t, cmd)))
}

func waitForPlanDigestChange(t *testing.T, namespace, nodeName, previousDigest string) {
	t.Helper()

	deadline := time.Now().Add(directNodeReadyTimeout)
	for time.Now().Before(deadline) {
		if digest := nodePlanDigest(t, namespace, nodeName); digest != "" &&
			digest != previousDigest {
			return
		}

		time.Sleep(directPollInterval)
	}

	t.Fatalf("plan digest for %q never moved off %q", nodeName, previousDigest)
}

// observeDevicePod returns the single running device Pod for a Node along with its application
// container image, failing when the Pod is not exactly one or not fully ready.
func observeDevicePod(t *testing.T, namespace, nodeName string) devicePodObservation {
	t.Helper()

	pods := listPods(t, namespace, "c9s.run/direct-workload="+nodeName)
	if len(pods.Items) != 1 {
		t.Fatalf("device Pods for %q = %d, want exactly 1", nodeName, len(pods.Items))
	}

	pod := pods.Items[0]
	for _, status := range pod.Status.ContainerStatuses {
		if !status.Ready {
			t.Fatalf("device Pod %q container %q is not ready", pod.Metadata.Name, status.Name)
		}
	}

	image := ""
	containerName := ""
	primaryContainer := pod.Metadata.Annotations[clabernetestesthelper.DefaultDeviceContainerAnnotation]

	for _, container := range pod.Spec.Containers {
		if primaryContainer != "" && container.Name == primaryContainer {
			image = container.Image
			containerName = container.Name
		}
	}

	if image == "" {
		t.Fatalf("device Pod %q has no device application container", pod.Metadata.Name)
	}

	return devicePodObservation{
		podName:       pod.Metadata.Name,
		containerName: containerName,
		image:         image,
	}
}

// waitForWorkerArtifactCollection asserts that completed planner-session Pods are removed once
// their records are persisted rather than accumulating forever.
func waitForWorkerArtifactCollection(t *testing.T, namespace string) {
	t.Helper()

	deadline := time.Now().Add(directNodeReadyTimeout)

	var remaining int

	for time.Now().Before(deadline) {
		pods := listPods(
			t,
			namespace,
			"app.kubernetes.io/name=clabernetes-planner",
		)

		remaining = len(pods.Items)
		if remaining == 0 {
			return
		}

		time.Sleep(directPollInterval)
	}

	t.Fatalf("planning worker Pods were never collected: %d remain", remaining)
}

type podList struct {
	Items []struct {
		Metadata struct {
			Name        string            `json:"name"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Containers []struct {
				Name  string `json:"name"`
				Image string `json:"image"`
			} `json:"containers"`
		} `json:"spec"`
		Status struct {
			ContainerStatuses []struct {
				Name  string `json:"name"`
				Ready bool   `json:"ready"`
			} `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

func listPods(t *testing.T, namespace, selector string) podList {
	t.Helper()

	cmd := exec.CommandContext( //nolint:gosec
		t.Context(),
		"kubectl",
		"get",
		"pods",
		"--namespace",
		namespace,
		"--selector",
		selector,
		"-o",
		"json",
	)

	output := clabernetestesthelper.Execute(t, cmd)

	var pods podList
	if err := json.Unmarshal(output, &pods); err != nil {
		t.Fatalf("failed decoding Pod list: %s", err)
	}

	return pods
}
