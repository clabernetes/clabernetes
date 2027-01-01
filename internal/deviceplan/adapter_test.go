//nolint:err113,gocyclo,nestif // dense fixture-driven tests exercise one boundary end to end.
package deviceplan_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	clabernetesinternaldeviceplan "github.com/clabernetes/clabernetes/internal/deviceplan"
	clabernetesinternaldirectruntime "github.com/clabernetes/clabernetes/internal/directruntime"
	clabcert "github.com/srl-labs/containerlab/cert"
	clabexec "github.com/srl-labs/containerlab/exec"
	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	"golang.org/x/sys/unix"
)

const syntheticKind = "future-kind"

// syntheticImportedNode models a node implementation that appeared in a newer containerlab
// dependency. It deliberately lives behind the exported containerlab Node interface so the test
// fails if c9s requires a matching kind registration, switch branch, or fixture.
type syntheticImportedNode struct {
	clabnodes.DefaultNode
}

type syntheticLogStreamer struct {
	mu     sync.Mutex
	target string
}

func (s *syntheticLogStreamer) StreamLogs(
	_ context.Context,
	target string,
) (io.ReadCloser, error) {
	s.mu.Lock()
	s.target = target
	s.mu.Unlock()

	return io.NopCloser(strings.NewReader("package-observed-boot\n")), nil
}

func (s *syntheticLogStreamer) Target() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.target
}

func (n *syntheticImportedNode) Init(
	config *clabtypes.NodeConfig,
	options ...clabnodes.NodeOption,
) error {
	n.DefaultNode = *clabnodes.NewDefaultNode(n)

	n.Cfg = config
	for _, option := range options {
		option(n)
	}

	inspect, err := n.Runtime.InspectImage(context.Background(), config.Image)
	if err != nil {
		return err
	}

	if config.NodeType == "metadata-gated-test" && inspect.Config.Labels["required"] != "true" {
		return errors.New("synthetic package requires explicit image labels")
	}

	if config.MgmtIntf == "" {
		config.MgmtIntf = "imported-mgmt"
	}

	config.RestartPolicy = "imported-default"
	if config.NodeType == "renderable-test" || config.NodeType == "symlink-artifact-test" {
		config.RestartPolicy = "always"
	}

	if config.NodeType == "renderable-test" {
		config.CapAdd = append(config.CapAdd, "SYS_ADMIN")
		config.Tmpfs = map[string]string{
			"/run/future-package": "rw,nosuid,nodev,noexec,size=8M",
		}
	}

	if config.NodeType == "certificate-test" {
		issue := true
		config.Certificate.Issue = &issue
		config.Certificate.SANs = append(config.Certificate.SANs, "future-package.example")
	}

	config.Env["IMPORTED_WORKSPACE"] = filepath.Join(config.LabDir, "generated")
	config.Binds = append(
		config.Binds,
		filepath.Join(config.LabDir, "generated")+":/etc/generated:ro",
	)

	generatedDir := filepath.Join(config.LabDir, "generated")
	if config.NodeType == "no-artifact-test" {
		return nil
	}
	if err := os.MkdirAll(generatedDir, 0o750); err != nil {
		return err
	}

	if config.NodeType == "oversized-artifact-test" {
		return os.WriteFile( //nolint:gosec // test fixture permissions.
			filepath.Join(generatedDir, "oversized.conf"),
			bytes.Repeat([]byte("x"), clabernetesinternaldeviceplan.MaxPlanArtifactBytes+1),
			0o640,
		)
	}

	if err := os.WriteFile( //nolint:gosec // test fixture permissions.
		filepath.Join(generatedDir, "imported.conf"),
		[]byte("generated\n"),
		0o640,
	); err != nil {
		return err
	}

	if config.NodeType == "management-render-test" {
		rendered := "mgmt none\n"
		if config.MgmtIPv4Address != "" {
			rendered = fmt.Sprintf(
				"mgmt %s/%d gw %s\n",
				config.MgmtIPv4Address,
				config.MgmtIPv4PrefixLength,
				config.MgmtIPv4Gateway,
			)
		}

		if err := os.WriteFile( //nolint:gosec // test fixture permissions.
			filepath.Join(generatedDir, "mgmt.conf"),
			[]byte(rendered),
			0o640,
		); err != nil {
			return err
		}
	}

	if config.NodeType != "symlink-artifact-test" {
		return nil
	}

	targetDirectory := filepath.Join(generatedDir, "target")
	if err := os.MkdirAll(targetDirectory, 0o750); err != nil {
		return err
	}

	if err := os.WriteFile( //nolint:gosec // test fixture permissions.
		filepath.Join(targetDirectory, "value"),
		[]byte("package-target\n"),
		0o640,
	); err != nil {
		return err
	}

	return os.Symlink("target", filepath.Join(generatedDir, "alias"))
}

func (*syntheticImportedNode) LinkApplyMode(context.Context) clabnodes.LinkApplyMode {
	return clabnodes.LinkApplyModeLive
}

func (n *syntheticImportedNode) IsHealthy(ctx context.Context) (bool, error) {
	if n.Config().NodeType != "readiness-test" {
		return n.DefaultNode.IsHealthy(ctx)
	}

	return n.Config().MgmtIntf == "imported-mgmt" &&
		len(n.GetEndpoints()) == 1 &&
		n.GetEndpoints()[0].GetIfaceName() == "mapped-eth1", nil
}

func (n *syntheticImportedNode) CheckDeploymentConditions(ctx context.Context) error {
	if n.Config().NodeType == "condition-failure-test" {
		return errors.New("synthetic target-worker requirement is absent")
	}

	return n.DefaultNode.CheckDeploymentConditions(ctx)
}

func (n *syntheticImportedNode) Deploy(
	ctx context.Context,
	params *clabnodes.DeployParams,
) error {
	if n.Config().NodeType == "deployment-replay-test" {
		if err := n.DefaultNode.Deploy(ctx, params); err != nil {
			return err
		}

		hostsPath, err := n.Runtime.GetHostsPath(ctx, n.Config().LongName)
		if err != nil {
			return err
		}

		//nolint:gosec // test-controlled path.
		hostsFile, err := os.OpenFile(
			hostsPath,
			os.O_APPEND|os.O_WRONLY,
			0o600,
		) //nolint:gosec // test-controlled path.
		if err != nil {
			return err
		}

		if _, err = hostsFile.WriteString("192.0.2.20 replayed-package-host\n"); err != nil {
			_ = hostsFile.Close()

			return err
		}

		if err = hostsFile.Close(); err != nil {
			return err
		}

		result, err := n.Runtime.Exec(
			ctx,
			n.Config().LongName,
			clabexec.NewExecCmdFromSlice([]string{"/bin/false"}),
		)
		if err != nil {
			return err
		}

		if result.GetReturnCode() != 0 {
			return errors.New("deployment operation executed while reconstructing package state")
		}

		return nil
	}

	if n.Config().NodeType == "deployment-operations-test" {
		if err := n.DefaultNode.Deploy(ctx, params); err != nil {
			return err
		}

		if err := n.Runtime.CopyToContainer(
			ctx,
			n.Config().LongName,
			"/etc/imported-deploy.conf",
			filepath.Join(n.Config().LabDir, "generated", "imported.conf"),
		); err != nil {
			return err
		}

		if err := n.Runtime.WriteToStdinNoWait(
			ctx,
			n.Config().LongName,
			[]byte("package-deploy-stdin\n"),
		); err != nil {
			return err
		}

		return n.Runtime.ExecNotWait(
			ctx,
			n.Config().LongName,
			clabexec.NewExecCmdFromSlice([]string{"package-deploy-command", "--apply"}),
		)
	}

	if n.Config().NodeType != "multi-container-test" &&
		n.Config().NodeType != "multi-container-operations-test" &&
		n.Config().NodeType != "component-exec-target-test" {
		return n.DefaultNode.Deploy(ctx, params)
	}

	root := *n.Config()
	root.LongName += "-root"
	root.ShortName += "-root"

	rootID, err := n.Runtime.CreateContainer(ctx, &root)
	if err != nil {
		return err
	}

	if _, err = n.Runtime.StartContainer(ctx, rootID, n); err != nil {
		return err
	}

	component := *n.Config()
	component.LongName += "-component"
	component.ShortName += "-component"
	component.Image = "example/future-component:1"
	component.NetworkMode = "container:" + rootID

	componentID, err := n.Runtime.CreateContainer(ctx, &component)
	if err != nil {
		return err
	}

	if _, err = n.Runtime.StartContainer(ctx, componentID, n); err != nil {
		return err
	}

	if n.Config().NodeType == "multi-container-operations-test" {
		return n.Runtime.ExecNotWait(
			ctx,
			componentID,
			clabexec.NewExecCmdFromSlice([]string{"component-deploy-command"}),
		)
	}

	return nil
}

func (n *syntheticImportedNode) GetContainers(
	ctx context.Context,
) ([]clabruntime.GenericContainer, error) {
	if n.Config().NodeType != "multi-container-test" &&
		n.Config().NodeType != "multi-container-operations-test" &&
		n.Config().NodeType != "component-exec-target-test" {
		return n.DefaultNode.GetContainers(ctx)
	}

	return n.Runtime.ListContainers(ctx, []*clabtypes.GenericFilter{{
		FilterType: "name", Match: n.Config().LongName + "-root",
	}})
}

func (n *syntheticImportedNode) GetContainerName() string {
	if n.Config().NodeType == "component-exec-target-test" {
		return n.Config().LongName + "-component"
	}

	return n.DefaultNode.GetContainerName()
}

func (n *syntheticImportedNode) DeployEndpoints(ctx context.Context) error {
	switch n.Config().NodeType {
	case "postdeploy-test":
		marker := filepath.Join(n.Config().LabDir, "package-deploy-endpoints-ran")
		if err := os.WriteFile(marker, []byte("package-owned"), 0o600); err != nil {
			return err
		}
	case "pre-realized-endpoint-test":
		endpoints := n.GetEndpoints()
		if len(endpoints) != 1 || !endpoints[0].IsRuntimeDiscovered() ||
			endpoints[0].GetLink() == nil || endpoints[0].GetLink().GetMTU() != 9000 ||
			endpoints[0].GetIPv4Addr().String() != "192.0.2.5/24" ||
			endpoints[0].GetIPv6Addr().String() != "2001:db8::5/64" {
			return errors.New("package endpoint does not retain pre-realized topology metadata")
		}

		return n.DefaultNode.DeployEndpoints(ctx)
	case "endpoint-namespace-capability-test":
		// Model an imported implementation that treats a missing host/device namespace
		// distinction as an optional warning. The generic c9s boundary must retain the
		// capability failure even though the package hook returns success.
		_, _ = n.Runtime.GetNSPath(ctx, n.Config().LongName)

		return nil
	case "endpoint-application-exec-capability-test":
		// Endpoint hooks execute from the host namespace. An application command must
		// fail by generic capability instead of accidentally running in the helper.
		_, _ = n.Runtime.Exec(
			ctx,
			n.Config().LongName,
			clabexec.NewExecCmdFromSlice([]string{"package-owned-command"}),
		)

		return nil
	}

	return n.DefaultNode.DeployEndpoints(ctx)
}

func (n *syntheticImportedNode) PostDeployEndpoints(ctx context.Context) error {
	if n.Config().NodeType == "postdeploy-test" {
		deployed, err := os.ReadFile(
			filepath.Join(n.Config().LabDir, "package-deploy-endpoints-ran"),
		)
		if err != nil || string(deployed) != "package-owned" {
			return errors.New("endpoint deployment did not precede post-deployment fixup")
		}

		return os.WriteFile(
			filepath.Join(n.Config().LabDir, "package-post-deploy-endpoints-ran"),
			[]byte("package-owned"),
			0o600,
		)
	}

	return n.DefaultNode.PostDeployEndpoints(ctx)
}

// flakyPostDeploy models an appliance whose own first-boot initialization races the hook: the
// first invocation reports a plain not-ready error, later invocations succeed.
func flakyPostDeploy(labDir string) error {
	attempted := filepath.Join(labDir, "package-post-deploy-attempted")
	if _, err := os.Stat(attempted); err != nil {
		if writeErr := os.WriteFile(attempted, []byte("first"), 0o600); writeErr != nil {
			return writeErr
		}

		return errors.New("appliance initialization has not finished")
	}

	return os.WriteFile(
		filepath.Join(labDir, "package-post-deploy-ran"),
		[]byte("package-owned"),
		0o600,
	)
}

func (n *syntheticImportedNode) PostDeploy(
	ctx context.Context,
	_ *clabnodes.PostDeployParams,
) error {
	if n.Config().NodeType == "log-stream-test" {
		logs, err := n.Runtime.StreamLogs(ctx, n.Config().LongName)
		if err != nil {
			return err
		}

		raw, err := io.ReadAll(logs)
		if closeErr := logs.Close(); err == nil {
			err = closeErr
		}

		if err != nil {
			return err
		}

		if string(raw) != "package-observed-boot\n" {
			return errors.New("package observed unexpected application logs")
		}

		return os.WriteFile(
			filepath.Join(n.Config().LabDir, "package-log-stream-ran"),
			raw,
			0o600,
		)
	}

	if n.Config().NodeType == "postdeploy-flaky-test" {
		return flakyPostDeploy(n.Config().LabDir)
	}

	if n.Config().NodeType == "postdeploy-test" ||
		n.Config().NodeType == "deployment-replay-test" {
		if status := n.Runtime.GetContainerStatus(ctx, n.Config().LongName); status != clabruntime.Running {
			return errors.New("synthetic package did not observe its running application container")
		}

		marker := filepath.Join(n.Config().LabDir, "package-post-deploy-ran")

		result, err := n.Runtime.Exec(
			ctx,
			n.Config().LongName,
			clabexec.NewExecCmdFromSlice([]string{
				"/bin/sh", "-c", "printf package-owned > " + marker,
			}),
		)
		if err != nil {
			return err
		}

		if result.GetReturnCode() != 0 {
			return errors.New("synthetic package post-deploy command failed")
		}

		return nil
	}

	runtimeID := n.Config().LongName
	if n.Config().NodeType == "multi-container-test" {
		runtimeID += "-root"
	}

	if n.Config().NodeType == "component-exec-target-test" {
		runtimeID += "-component"
	}

	hostsPath, err := n.Runtime.GetHostsPath(ctx, runtimeID)
	if err != nil {
		return err
	}

	//nolint:gosec // test-controlled path.
	hostsFile, err := os.OpenFile(
		hostsPath,
		os.O_APPEND|os.O_WRONLY,
		0o600,
	) //nolint:gosec // test-controlled path.
	if err != nil {
		return err
	}

	if _, err = hostsFile.WriteString("192.0.2.10 package-derived-host\n"); err != nil {
		_ = hostsFile.Close()

		return err
	}

	if err = hostsFile.Close(); err != nil {
		return err
	}

	if err := n.Runtime.CopyToContainer(
		ctx,
		runtimeID,
		"/etc/imported-post.conf",
		filepath.Join(n.Config().LabDir, "generated", "imported.conf"),
	); err != nil {
		return err
	}

	if err := n.Runtime.WriteToStdinNoWait(
		ctx,
		runtimeID,
		[]byte("package-derived-stdin\n"),
	); err != nil {
		return err
	}

	return n.Runtime.ExecNotWait(
		ctx,
		runtimeID,
		clabexec.NewExecCmdFromSlice([]string{"imported-post-deploy", "--apply"}),
	)
}

func (n *syntheticImportedNode) SaveConfig(
	ctx context.Context,
) (*clabnodes.SaveConfigResult, error) {
	if n.Config().NodeType != "save-test" {
		return n.DefaultNode.SaveConfig(ctx)
	}

	result, err := n.RunExec(
		ctx,
		clabexec.NewExecCmdFromSlice([]string{
			"/bin/sh", "-c", "printf package-owned-save",
		}),
	)
	if err != nil {
		return nil, err
	}

	if result.GetReturnCode() != 0 {
		return nil, errors.New("synthetic package save command failed")
	}

	configPath := filepath.Join(n.Config().LabDir, "saved.conf")
	if err = os.WriteFile(configPath, result.GetStdOutByteSlice(), 0o600); err != nil {
		return nil, err
	}

	return &clabnodes.SaveConfigResult{ConfigPath: configPath}, nil
}

func (n *syntheticImportedNode) PreDeploy(
	ctx context.Context,
	params *clabnodes.PreDeployParams,
) error {
	if err := n.DefaultNode.PreDeploy(ctx, params); err != nil {
		return err
	}

	if n.Config().NodeType == "predeploy-panic-test" {
		var missing *int

		_ = *missing
	}

	if n.Config().NodeType == "directory-metadata-test" {
		directory := filepath.Join(n.Config().LabDir, "generated", "metadata")
		if err := os.MkdirAll(directory, 0o710); err != nil {
			return err
		}

		if err := os.Chmod(directory, 0o710); err != nil { //nolint:gosec // test fixture permissions.
			return err
		}

		return unix.Setxattr(
			directory,
			"user.containerlab-package-test",
			[]byte("opaque-package-metadata"),
			0,
		)
	}

	if n.Config().NodeType == "artifact-ownership-test" {
		directory := filepath.Join(n.Config().LabDir, "generated", "owned")
		if err := os.MkdirAll(directory, 0o750); err != nil {
			return err
		}

		return os.Chown(directory, 1234, 2345)
	}

	if n.Config().NodeType == "certificate-test" {
		certificate, err := n.LoadOrGenerateCertificate(ctx, params.Cert, params.TopologyName)
		if err != nil {
			return err
		}

		authority, err := params.Cert.LoadCaCert()
		if err != nil {
			return err
		}

		return os.WriteFile(
			filepath.Join(n.Config().LabDir, "generated", "tls.pem"),
			append(
				append(append([]byte{}, certificate.Cert...), certificate.Key...),
				authority.Cert...),
			0o600,
		)
	}

	if n.Config().NodeType != "payload-workspace-test" &&
		n.Config().NodeType != "config-vars-test" {
		return nil
	}

	content, err := os.ReadFile(n.Config().StartupConfig)
	if err != nil {
		return err
	}

	if n.Config().NodeType == "config-vars-test" {
		return n.GenerateConfig(
			ctx,
			filepath.Join(n.Config().LabDir, "generated", "rendered.conf"),
			string(content),
		)
	}

	return os.WriteFile( //nolint:gosec // the path is test-controlled.
		filepath.Join(n.Config().LabDir, "generated", "payload-derived.conf"),
		append([]byte("derived:"), content...),
		0o600,
	)
}

func TestPlanRendersConfigVarsThroughImportedStartupConfig(t *testing.T) {
	t.Parallel()

	t.Run("nested values", func(t *testing.T) {
		t.Parallel()

		input := singleNodeInput(syntheticKind, "example/future:1")
		input.Nodes[0].Type = "config-vars-test"
		input.Nodes[0].Definition = mustJSON(t, map[string]any{
			"kind": syntheticKind, "type": input.Nodes[0].Type, "image": "example/future:1",
			"startup-config": "router={{ index (index .Config.Vars \"router\") \"id\" }}\n" +
				"as={{ index (index .Config.Vars \"router\") \"as\" }}\n" +
				"ifaces={{ range $iface := index .Config.Vars \"ifaces\" }}{{ $iface }},{{ end }}\n" +
				"enabled={{ index .Config.Vars \"enabled\" }}\n",
			"config": map[string]any{"vars": map[string]any{
				"router": map[string]any{"id": "100.0.1.2", "as": 64999},
				"ifaces": []int{1, 2, 3}, "enabled": true,
			}},
		})

		plan, artifacts, err := (clabernetesinternaldeviceplan.Adapter{
			Registry: newSyntheticRegistry(t), Revision: "config-vars-v1",
		}).PlanArtifacts(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Nodes) != 1 {
			t.Fatalf("planned Nodes = %#v, want one", plan.Nodes)
		}

		const expected = "router=100.0.1.2\nas=64999\nifaces=1,2,3,\nenabled=true\n"
		found := false
		for _, artifact := range artifacts {
			if artifact.ArtifactPath == "generated/rendered.conf" {
				found = true
				if string(artifact.Data) != expected {
					t.Fatalf("rendered startup config = %q, want %q", artifact.Data, expected)
				}
			}
		}
		if !found {
			t.Fatalf("rendered startup-config artifact is absent: %#v", artifacts)
		}
	})

	t.Run("no startup config consumer", func(t *testing.T) {
		t.Parallel()

		input := singleNodeInput(syntheticKind, "example/future:1")
		input.Nodes[0].Definition = mustJSON(t, map[string]any{
			"kind": syntheticKind, "image": "example/future:1",
			"config": map[string]any{"vars": map[string]any{"unused": "value"}},
		})

		plan, err := (clabernetesinternaldeviceplan.Adapter{
			Registry: newSyntheticRegistry(t), Revision: "config-vars-v1",
		}).Plan(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Nodes) != 1 {
			t.Fatalf("planned Nodes = %#v, want one", plan.Nodes)
		}
	})
}

func TestPackageRequestedCertificatesFlowWithoutKindMapping(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "certificate-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": "certificate-test", "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "certificate-discovery-v1",
	}

	discovery, err := adapter.DiscoverImages(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	if len(discovery.Certificates) != 1 ||
		!slices.Contains(discovery.Certificates[0].DNSNames, "future-package.example") {
		t.Fatalf("package certificate requirements = %#v", discovery.Certificates)
	}

	requirement := discovery.Certificates[0]
	certificateInputs, root := materializeCertificateRequirements(t, discovery.Certificates)
	input.Certificates = certificateInputs
	certificateKey, privateKeyKey := clabernetesinternaldeviceplan.CertificateMaterialKeys(
		requirement.NodeID,
		requirement.StorageName,
	)

	//nolint:gosec // test-controlled path.
	nodeCertificate, err := os.ReadFile(
		filepath.Join(root, certificateKey),
	) //nolint:gosec // test-controlled path.
	if err != nil {
		t.Fatal(err)
	}

	//nolint:gosec // test-controlled path.
	nodePrivateKey, err := os.ReadFile(
		filepath.Join(root, privateKeyKey),
	) //nolint:gosec // test-controlled path.
	if err != nil {
		t.Fatal(err)
	}

	adapter.CertificateRoot = root

	plan, payloadRoot := planProjectedArtifacts(t, adapter, input)
	if !containsFileSource(plan.Files, clabernetesinternaldeviceplan.FileSourcePlanArtifact) {
		t.Fatalf("generated files = %#v", plan.Files)
	}

	canonical, err := plan.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(canonical, nodePrivateKey) {
		t.Fatal("private key bytes leaked into the canonical plan")
	}

	artifactRoot := filepath.Join(t.TempDir(), "artifacts")
	if err = testPreparer(adapter, payloadRoot).Prepare(
		context.Background(), input, plan, artifactRoot,
	); err != nil {
		t.Fatal(err)
	}

	staged, err := os.ReadFile(filepath.Join( //nolint:gosec // test-controlled path.
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(requirement.NodeID),
		"generated",
		"tls.pem",
	))
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(staged, nodeCertificate) ||
		!bytes.Contains(staged, nodePrivateKey) {
		t.Fatal("prepared certificate-backed artifact does not contain accepted material")
	}
}

func TestImageDiscoveryDoesNotInventCertificateRequest(t *testing.T) {
	t.Parallel()

	discovery, err := (clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "certificate-discovery-v1",
	}).DiscoverImages(
		context.Background(),
		singleNodeInput(syntheticKind, "example/future:1"),
	)
	if err != nil {
		t.Fatal(err)
	}

	if len(discovery.Certificates) != 0 {
		t.Fatalf("unrequested package certificates = %#v", discovery.Certificates)
	}
}

func TestPackageGeneratedDirectoryMetadataFlowsWithoutKindMapping(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "directory-metadata-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": input.Nodes[0].Type, "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "directory-metadata-v1",
	}

	plan, payloadRoot := planProjectedArtifacts(t, adapter, input)

	attributeName := "user.containerlab-package-test"
	attributeValue := []byte("opaque-package-metadata")
	found := false

	for _, file := range plan.Files {
		if file.ArtifactPath != "generated/metadata" ||
			file.ArtifactKind != clabernetesinternaldeviceplan.ArtifactDirectory {
			continue
		}

		found = file.Mode == 0o710 && len(file.ExtendedAttributes) == 1 &&
			file.ExtendedAttributes[0].Name == attributeName &&
			file.ExtendedAttributes[0].Digest == clabernetesinternaldeviceplan.Digest(
				attributeValue,
			)
	}

	if !found {
		t.Fatalf("package directory metadata is absent from the generic plan: %#v", plan.Files)
	}

	artifactRoot := t.TempDir()
	err := testPreparer(adapter, payloadRoot).Prepare(
		context.Background(),
		input,
		plan,
		artifactRoot,
	)
	if err != nil {
		t.Fatal(err)
	}

	directory := filepath.Join(
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
		"generated",
		"metadata",
	)

	info, err := os.Stat(directory)
	if err != nil || info.Mode().Perm() != 0o710 {
		t.Fatalf("prepared directory mode = %v, err=%v", info, err)
	}

	size, err := unix.Getxattr(directory, attributeName, nil)
	if err != nil {
		t.Fatal(err)
	}

	value := make([]byte, size)
	if _, err = unix.Getxattr(directory, attributeName, value); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(value, attributeValue) {
		t.Fatalf("prepared directory attribute = %q", value)
	}
}

func TestPackageGeneratedOwnershipFlowsWithoutKindMapping(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("generic ownership capture requires the preparation worker's root identity")
	}

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "artifact-ownership-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": input.Nodes[0].Type, "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "artifact-ownership-v1",
	}

	plan, payloadRoot := planProjectedArtifacts(t, adapter, input)
	found := false

	for _, file := range plan.Files {
		if file.ArtifactPath == "generated/owned" &&
			file.ArtifactKind == clabernetesinternaldeviceplan.ArtifactDirectory &&
			file.UID != nil && *file.UID == 1234 && file.GID != nil && *file.GID == 2345 {
			found = true
		}
	}

	if !found {
		t.Fatalf("package ownership is absent from the generic plan: %#v", plan.Files)
	}

	artifactRoot := t.TempDir()
	err := testPreparer(adapter, payloadRoot).Prepare(
		context.Background(),
		input,
		plan,
		artifactRoot,
	)
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Join(
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
		"generated",
		"owned",
	))
	if err != nil {
		t.Fatal(err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 1234 || stat.Gid != 2345 {
		t.Fatalf("prepared package ownership = %#v", info.Sys())
	}
}

func (n *syntheticImportedNode) AddEndpoint(endpoint clablinks.Endpoint) error {
	if endpoint.GetLink() == nil || endpoint.GetLink().GetMTU() <= 0 {
		return errors.New("synthetic package endpoint is missing accepted topology Link metadata")
	}

	if endpoint.IsRuntimeDiscovered() && n.Config().NodeType != "pre-realized-endpoint-test" {
		return errors.New("synthetic package endpoint is unexpectedly runtime-discovered")
	}

	requestedName := endpoint.GetIfaceName()
	endpoint.SetIfaceName("mapped-" + requestedName)
	endpoint.SetIfaceAlias(requestedName)

	return n.DefaultNode.AddEndpoint(endpoint)
}

func newSyntheticRegistry(t *testing.T) *clabnodes.NodeRegistry {
	t.Helper()

	registry := clabnodes.NewNodeRegistry()

	err := registry.Register(
		[]string{syntheticKind},
		func() clabnodes.Node { return &syntheticImportedNode{} },
		clabnodes.NewNodeRegistryEntryAttributes(nil, nil, nil).WithPrivilegedByDefault(false),
	)
	if err != nil {
		t.Fatal(err)
	}

	return registry
}

func materializeCertificateRequirements(
	t *testing.T,
	requirements []clabernetesinternaldeviceplan.CertificateRequirement,
) ([]clabernetesinternaldeviceplan.CertificateInput, string) {
	t.Helper()

	if len(requirements) == 0 {
		return nil, ""
	}

	root := t.TempDir()
	ca := clabcert.NewCA()

	caCertificate, err := ca.GenerateCACert(&clabcert.CACSRInput{
		CommonName: "test CA", Country: "US", Organization: "test",
		Expiry: 24 * time.Hour, KeySize: 2048,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err = ca.SetCACert(caCertificate); err != nil {
		t.Fatal(err)
	}

	for name, content := range map[string][]byte{
		clabernetesinternaldeviceplan.CertificateCACertKey: caCertificate.Cert,
		clabernetesinternaldeviceplan.CertificateCAKeyKey:  caCertificate.Key,
	} {
		if err = os.WriteFile(filepath.Join(root, name), content, 0o400); err != nil {
			t.Fatal(err)
		}
	}

	inputs := make([]clabernetesinternaldeviceplan.CertificateInput, 0, len(requirements))
	for _, requirement := range requirements {
		hosts := append(slices.Clone(requirement.DNSNames), requirement.IPAddresses...)

		validity := time.Duration(requirement.ValidityNanoseconds)
		if validity == 0 {
			validity = 365 * 24 * time.Hour
		}

		certificate, issueErr := ca.GenerateAndSignNodeCert(&clabcert.NodeCSRInput{
			Hosts: hosts, CommonName: requirement.CommonName,
			Country: requirement.Country, Locality: requirement.Locality,
			Organization:     requirement.Organization,
			OrganizationUnit: requirement.OrganizationalUnit,
			Expiry:           validity, KeySize: requirement.KeySize,
		})
		if issueErr != nil {
			t.Fatal(issueErr)
		}

		certificateKey, privateKeyKey := clabernetesinternaldeviceplan.CertificateMaterialKeys(
			requirement.NodeID,
			requirement.StorageName,
		)
		for name, content := range map[string][]byte{
			certificateKey: certificate.Cert, privateKeyKey: certificate.Key,
		} {
			if err = os.WriteFile(filepath.Join(root, name), content, 0o400); err != nil {
				t.Fatal(err)
			}
		}

		inputs = append(inputs, clabernetesinternaldeviceplan.CertificateInput{
			NodeID: requirement.NodeID, StorageName: requirement.StorageName,
			CertificateDigest:   clabernetesinternaldeviceplan.Digest(certificate.Cert),
			PrivateKeyDigest:    clabernetesinternaldeviceplan.Digest(certificate.Key),
			CACertificateDigest: clabernetesinternaldeviceplan.Digest(caCertificate.Cert),
			CAPrivateKeyDigest:  clabernetesinternaldeviceplan.Digest(caCertificate.Key),
		})
	}

	return inputs, root
}

func TestAdapterAutomaticallyEvaluatesNewRegistryKind(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")

	evaluation, err := (clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t),
		Revision: "automatic-kind-v1",
	}).Evaluate(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	if got, want := len(evaluation.Nodes), 1; got != want {
		t.Fatalf("evaluated Nodes = %d, want %d", got, want)
	}

	node := evaluation.Nodes[0]
	if node.Config.Kind != syntheticKind || node.Config.ShortName != node.Input.Name {
		t.Fatalf("evaluated config identity = %#v, input = %#v", node.Config, node.Input)
	}

	if node.Config.RestartPolicy != "imported-default" {
		t.Fatalf("restart policy = %q, want imported default", node.Config.RestartPolicy)
	}

	if node.PrivilegedByDefault {
		t.Fatal("registry privilege metadata was not consumed")
	}

	if node.LinkApplyMode != clabernetesinternaldeviceplan.LinkApplyLive {
		t.Fatalf("link apply mode = %q, want Live", node.LinkApplyMode)
	}

	if got, want := node.RuntimeCalls, []string{
		"runtime.Mgmt",
		"runtime.InspectImage",
		"runtime.PullImage",
		"runtime.CreateContainer",
		"runtime.StartContainer",
		"runtime.ListContainers",
		"runtime.ListContainers",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("runtime calls = %#v, want %#v", got, want)
	}

	if got, want := len(node.Images), 1; got != want || node.Images[0].Role != "image" {
		t.Fatalf("imported image roles = %#v, want one primary image", node.Images)
	}

	if got, want := len(node.GeneratedArtifacts), 3; got != want ||
		!hasGeneratedArtifact(node.GeneratedArtifacts, "generated/imported.conf") {
		t.Fatalf("generated artifacts = %#v, want imported runtime files", node.GeneratedArtifacts)
	}
}

func TestImportedHookRuntimePanicRetainsGenericCause(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "predeploy-panic-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": input.Nodes[0].Type, "image": "example/future:1",
	})
	_, err := (clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-panic-v1",
	}).Plan(context.Background(), input)

	var planningErr *clabernetesinternaldeviceplan.Error
	if !errors.As(err, &planningErr) ||
		planningErr.Code != clabernetesinternaldeviceplan.ErrorUnsupported ||
		planningErr.NodeID != input.Nodes[0].ID ||
		planningErr.Field != "preparation" ||
		planningErr.Behavior != "imported-pre-deploy" {
		t.Fatalf("preparation panic error = %#v, %v", planningErr, err)
	}

	cause := errors.Unwrap(planningErr)
	if cause == nil || !strings.Contains(cause.Error(), "nil pointer dereference") {
		t.Fatalf("preparation panic cause = %v", cause)
	}
}

func TestPackageOwnedPostDeployRunsForNewRegistryKindWithoutC9sRegistration(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "postdeploy-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": "postdeploy-test", "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-post-deploy-v1",
	}

	plan, err := adapter.Plan(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	if !containsImportedPostDeployAction(plan.Actions, plan.Containers[0].ID) {
		t.Fatalf("package post-deploy plan action = %#v", plan.Actions)
	}

	artifactRoot := t.TempDir()

	nodeRoot := filepath.Join(
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
	)
	if err = os.MkdirAll(nodeRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	runtime, err := clabernetesinternaldirectruntime.NewImportedApplicationRuntime(
		input,
		*plan,
		plan.Containers[0].ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if err = adapter.RunPostDeploy(
		context.Background(),
		input,
		*plan,
		plan.Containers[0].ID,
		t.TempDir(),
		artifactRoot,
		"",
		runtime,
	); err != nil {
		t.Fatal(err)
	}

	//nolint:gosec // test-controlled path.
	marker, err := os.ReadFile(
		filepath.Join(nodeRoot, "package-post-deploy-ran"),
	) //nolint:gosec // test-controlled path.
	if err != nil || string(marker) != "package-owned" {
		t.Fatalf("package post-deploy marker = %q, %v", marker, err)
	}
}

func TestImportedHooksCheckTargetWorkerRequirements(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "condition-failure-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": "condition-failure-test", "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t),
		Revision: "host-check",
	}
	plan, err := adapter.Plan(t.Context(), input)
	if err != nil {
		t.Fatalf("planning must not check the planner host: %v", err)
	}
	artifactRoot := t.TempDir()
	if err = os.MkdirAll(filepath.Join(artifactRoot, clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	runtime, err := clabernetesinternaldirectruntime.NewImportedApplicationRuntime(
		input,
		*plan,
		plan.Containers[0].ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	err = adapter.RunPostDeploy(
		t.Context(),
		input,
		*plan,
		plan.Containers[0].ID,
		t.TempDir(),
		artifactRoot,
		"",
		runtime,
	)
	var planningErr *clabernetesinternaldeviceplan.Error
	if !errors.As(err, &planningErr) || planningErr.Behavior != "imported-deployment-conditions" {
		t.Fatalf("target host preflight error = %v", err)
	}

	endpointRuntime, err := clabernetesinternaldirectruntime.NewImportedEndpointRuntime(
		input, *plan, plan.Containers[0].ID, "/proc/self/ns/net",
	)
	if err != nil {
		t.Fatal(err)
	}
	err = adapter.RunDeployEndpoints(t.Context(), input, *plan, plan.Containers[0].ID,
		t.TempDir(), artifactRoot, "", endpointRuntime,
		func(operation func() error) error { return operation() })
	if !errors.As(err, &planningErr) || planningErr.Behavior != "imported-deployment-conditions" {
		t.Fatalf("endpoint initialization did not gate startup on host requirements: %v", err)
	}
}

func TestImportedConstructionPreservesStagedDeviceContent(t *testing.T) {
	t.Parallel()

	for _, nodeType := range []string{"postdeploy-test", "save-test"} {
		t.Run(nodeType, func(t *testing.T) {
			t.Parallel()
			input := singleNodeInput(syntheticKind, "example/future:1")
			input.Nodes[0].Type = nodeType
			input.Nodes[0].Definition = mustJSON(t, map[string]string{
				"kind": syntheticKind, "type": nodeType, "image": "example/future:1",
			})
			adapter := clabernetesinternaldeviceplan.Adapter{
				Registry: newSyntheticRegistry(t),
				Revision: "preserve-content",
			}
			plan, payloadRoot := planProjectedArtifacts(t, adapter, input)
			root := t.TempDir()
			if err := testPreparer(adapter, payloadRoot).Prepare(t.Context(), input, plan, root); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(
				root,
				clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
				"generated",
				"imported.conf",
			)
			if err := os.WriteFile(file, []byte("saved by device"), 0o600); err != nil {
				t.Fatal(err)
			}
			runtime, err := clabernetesinternaldirectruntime.NewImportedApplicationRuntime(
				input,
				plan,
				plan.Containers[0].ID,
			)
			if err != nil {
				t.Fatal(err)
			}
			if nodeType == "save-test" {
				err = adapter.RunSave(
					t.Context(),
					input,
					plan,
					plan.Containers[0].ID,
					root,
					runtime,
				)
			} else {
				err = adapter.RunPostDeploy(t.Context(), input, plan, plan.Containers[0].ID, t.TempDir(), root, "", runtime)
			}
			if err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(file) //nolint:gosec // test-owned artifact path.
			if err != nil || string(content) != "saved by device" {
				t.Fatalf("construction overwrote staged device content: %q, %v", content, err)
			}
		})
	}
}

func TestPackagePostDeployHookRetriesInPlaceWhileApplianceInitializes(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "postdeploy-flaky-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": "postdeploy-flaky-test", "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-post-deploy-retry-v1",
		PostDeployRetryWindow:  5 * time.Second,
		PostDeployRetryBackoff: 25 * time.Millisecond,
	}

	plan, err := adapter.Plan(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	artifactRoot := t.TempDir()

	nodeRoot := filepath.Join(
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
	)
	if err = os.MkdirAll(nodeRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	runtime, err := clabernetesinternaldirectruntime.NewImportedApplicationRuntime(
		input,
		*plan,
		plan.Containers[0].ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if err = adapter.RunPostDeploy(
		context.Background(),
		input,
		*plan,
		plan.Containers[0].ID,
		t.TempDir(),
		artifactRoot,
		"",
		runtime,
	); err != nil {
		t.Fatalf("post-deploy hook did not converge across the retry window: %v", err)
	}

	markerPath := filepath.Join(nodeRoot, "package-post-deploy-ran")

	marker, err := os.ReadFile(markerPath) //nolint:gosec // test-controlled path.
	if err != nil || string(marker) != "package-owned" {
		t.Fatalf("package post-deploy marker = %q, %v", marker, err)
	}
}

func TestPackageHostsOperationIsPlannedAsAppendAndPostDeployRunsLive(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "deployment-replay-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": input.Nodes[0].Type, "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-deployment-replay-v1",
	}

	plan, err := adapter.Plan(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	foundAppend := false

	for _, action := range plan.Actions {
		if action.Kind == clabernetesinternaldeviceplan.ActionFile && action.File != nil &&
			action.File.WriteMode == clabernetesinternaldeviceplan.FileWriteAppend {
			foundAppend = true
		}
	}

	if !foundAppend {
		t.Fatalf("package hosts operation was not mapped as an append: %#v", plan.Actions)
	}

	artifactRoot := t.TempDir()

	nodeRoot := filepath.Join(
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
	)
	if err = os.MkdirAll(nodeRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	runtime, err := clabernetesinternaldirectruntime.NewImportedApplicationRuntime(
		input,
		*plan,
		plan.Containers[0].ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if err = adapter.RunPostDeploy(
		context.Background(),
		input,
		*plan,
		plan.Containers[0].ID,
		t.TempDir(),
		artifactRoot,
		"",
		runtime,
	); err != nil {
		t.Fatal(err)
	}

	//nolint:gosec // test-controlled path.
	marker, err := os.ReadFile(
		filepath.Join(nodeRoot, "package-post-deploy-ran"),
	) //nolint:gosec // test-controlled path.
	if err != nil || string(marker) != "package-owned" {
		t.Fatalf("package post-deploy marker = %q, %v", marker, err)
	}
}

func TestImportedHookConstructionRejectsContainerIdentityDrift(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "postdeploy-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": "postdeploy-test", "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-container-identity-v1",
		PostDeployRetryWindow: time.Millisecond, PostDeployRetryBackoff: time.Millisecond,
	}
	plan, err := adapter.Plan(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	artifactRoot := t.TempDir()
	nodeRoot := filepath.Join(artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID))
	if err = os.MkdirAll(nodeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	// Input identity still matches, but this plan names a different runtime container.
	plan.Containers[0].RuntimeID += "-drifted"
	application, err := clabernetesinternaldirectruntime.NewImportedApplicationRuntime(
		input, *plan, plan.Containers[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := clabernetesinternaldirectruntime.NewImportedEndpointRuntime(
		input, *plan, plan.Containers[0].ID, "/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	for name, hook := range map[string]func() error{
		"post-deploy": func() error {
			return adapter.RunPostDeploy(t.Context(), input, *plan, plan.Containers[0].ID,
				t.TempDir(), artifactRoot, "", application)
		},
		"endpoints": func() error {
			return adapter.RunDeployEndpoints(t.Context(), input, *plan, plan.Containers[0].ID,
				t.TempDir(), artifactRoot, "", endpoint,
				func(operation func() error) error { return operation() })
		},
	} {
		var planningErr *clabernetesinternaldeviceplan.Error
		if err = hook(); !errors.As(err, &planningErr) ||
			planningErr.Behavior != "imported-container-inventory" {
			t.Fatalf("%s did not reject container identity mismatch: %v", name, err)
		}
	}
	for _, marker := range []string{"package-post-deploy-ran", "package-deploy-endpoints-ran"} {
		if _, err = os.Stat(filepath.Join(nodeRoot, marker)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("live hook ran before container identity was checked: %s: %v", marker, err)
		}
	}
}

func TestPackageOwnedLogStreamRunsForNewRegistryKindWithoutC9sRegistration(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "log-stream-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": input.Nodes[0].Type, "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-log-stream-v1",
	}

	plan, err := adapter.Plan(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	artifactRoot := t.TempDir()

	nodeRoot := filepath.Join(
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
	)
	if err = os.MkdirAll(nodeRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	streamer := &syntheticLogStreamer{}

	broker, err := clabernetesinternaldirectruntime.StartApplicationLogBroker(
		context.Background(),
		t.TempDir()+"/runtime.sock",
		map[string]string{plan.Containers[0].RuntimeID: "kubernetes-device-a"},
		streamer,
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = broker.Close() })

	runtime, err := clabernetesinternaldirectruntime.NewImportedApplicationRuntimeWithLogSocket(
		input,
		*plan,
		plan.Containers[0].ID,
		broker.SocketPath(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err = adapter.RunPostDeploy(
		context.Background(),
		input,
		*plan,
		plan.Containers[0].ID,
		t.TempDir(),
		artifactRoot,
		"",
		runtime,
	); err != nil {
		t.Fatal(err)
	}

	if got := streamer.Target(); got != "kubernetes-device-a" {
		t.Fatalf("package log target = %q", got)
	}

	//nolint:gosec // test-controlled path.
	raw, err := os.ReadFile(
		filepath.Join(nodeRoot, "package-log-stream-ran"),
	) //nolint:gosec // test-controlled path.
	if err != nil || string(raw) != "package-observed-boot\n" {
		t.Fatalf("package log marker = %q, %v", raw, err)
	}
}

func TestPackageOwnedDeployEndpointsRunsForNewRegistryKindWithoutC9sRegistration(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "postdeploy-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": input.Nodes[0].Type, "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-endpoints-v1",
	}

	plan, err := adapter.Plan(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	artifactRoot := t.TempDir()

	nodeRoot := filepath.Join(
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
	)
	if err = os.MkdirAll(nodeRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	runtime, err := clabernetesinternaldirectruntime.NewImportedEndpointRuntime(
		input,
		*plan,
		plan.Containers[0].ID,
		"/proc/self/ns/net",
	)
	if err != nil {
		t.Fatal(err)
	}

	if err = adapter.RunDeployEndpoints(
		context.Background(),
		input,
		*plan,
		plan.Containers[0].ID,
		t.TempDir(),
		artifactRoot,
		"",
		runtime,
		func(operation func() error) error { return operation() },
	); err != nil {
		t.Fatal(err)
	}

	//nolint:gosec // test-controlled path.
	marker, err := os.ReadFile(
		filepath.Join(nodeRoot, "package-deploy-endpoints-ran"),
	) //nolint:gosec // test-controlled path.
	if err != nil || string(marker) != "package-owned" {
		t.Fatalf("package endpoint marker = %q, %v", marker, err)
	}

	//nolint:gosec // test-controlled path.
	marker, err = os.ReadFile(
		filepath.Join(nodeRoot, "package-post-deploy-endpoints-ran"),
	) //nolint:gosec // test-controlled path.
	if err != nil || string(marker) != "package-owned" {
		t.Fatalf("package post-endpoint marker = %q, %v", marker, err)
	}
}

func TestImportedEndpointLifecycleRetainsTopologyMetadataWithoutRedeployingLink(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "pre-realized-endpoint-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": input.Nodes[0].Type, "image": "example/future:1",
	})
	input.Interfaces = []clabernetesinternaldeviceplan.InterfaceInput{{
		ID: "interface-a", NodeID: input.Nodes[0].ID, Name: "eth1", LinkID: "link-a",
		PeerNodeID: "peer-a", PeerInterface: "eth1", Connectivity: "wire",
		PeerTransport: "peer-a-wire", WireID: 101, MTU: 9000,
		IPv4: "192.0.2.5/24", IPv6: "2001:db8::5/64",
	}}
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-pre-realized-endpoint-v1",
	}

	plan, err := adapter.Plan(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	if len(plan.Interfaces) != 1 || plan.Interfaces[0].IPv4 != "192.0.2.5/24" ||
		plan.Interfaces[0].IPv6 != "2001:db8::5/64" {
		t.Fatalf("planned endpoint addresses = %#v", plan.Interfaces)
	}

	artifactRoot := t.TempDir()
	if err = os.MkdirAll(filepath.Join(
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
	), 0o700); err != nil {
		t.Fatal(err)
	}

	runtime, err := clabernetesinternaldirectruntime.NewImportedEndpointRuntime(
		input,
		*plan,
		plan.Containers[0].ID,
		"/proc/self/ns/net",
	)
	if err != nil {
		t.Fatal(err)
	}

	if err = adapter.RunDeployEndpoints(
		context.Background(),
		input,
		*plan,
		plan.Containers[0].ID,
		t.TempDir(),
		artifactRoot,
		"",
		runtime,
		func(operation func() error) error { return operation() },
	); err != nil {
		t.Fatal(err)
	}
}

func TestImportedEndpointHookFailsByGenericNamespaceCapability(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "endpoint-namespace-capability-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": input.Nodes[0].Type, "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-endpoint-v1",
	}

	plan, err := adapter.Plan(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	artifactRoot := t.TempDir()
	if err = os.MkdirAll(filepath.Join(
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
	), 0o700); err != nil {
		t.Fatal(err)
	}

	runtime, err := clabernetesinternaldirectruntime.NewImportedApplicationRuntime(
		input,
		*plan,
		plan.Containers[0].ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	err = adapter.RunDeployEndpoints(
		context.Background(),
		input,
		*plan,
		plan.Containers[0].ID,
		t.TempDir(),
		artifactRoot,
		"",
		runtime,
		func(operation func() error) error { return operation() },
	)

	var capabilityErr *clabernetesinternaldeviceplan.Error
	if !errors.As(err, &capabilityErr) ||
		capabilityErr.Code != clabernetesinternaldeviceplan.ErrorUnsupported ||
		capabilityErr.NodeID != input.Nodes[0].ID ||
		capabilityErr.Field != "runtime.networkNamespace" ||
		capabilityErr.Behavior != "runtime.GetNSPath" {
		t.Fatalf("RunDeployEndpoints() capability error = %#v, %v", capabilityErr, err)
	}
}

func TestImportedEndpointHookFailsByGenericApplicationExecCapability(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "endpoint-application-exec-capability-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": input.Nodes[0].Type, "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-endpoint-exec-v1",
	}

	plan, err := adapter.Plan(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	artifactRoot := t.TempDir()
	if err = os.MkdirAll(filepath.Join(
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
	), 0o700); err != nil {
		t.Fatal(err)
	}

	runtime, err := clabernetesinternaldirectruntime.NewImportedEndpointRuntime(
		input,
		*plan,
		plan.Containers[0].ID,
		"/proc/self/ns/net",
	)
	if err != nil {
		t.Fatal(err)
	}

	err = adapter.RunDeployEndpoints(
		context.Background(),
		input,
		*plan,
		plan.Containers[0].ID,
		t.TempDir(),
		artifactRoot,
		"",
		runtime,
		func(operation func() error) error { return operation() },
	)

	var capabilityErr *clabernetesinternaldeviceplan.Error
	if !errors.As(err, &capabilityErr) ||
		capabilityErr.Code != clabernetesinternaldeviceplan.ErrorUnsupported ||
		capabilityErr.NodeID != input.Nodes[0].ID ||
		capabilityErr.Field != "runtime.applicationExec" ||
		capabilityErr.Behavior != "runtime.Exec" {
		t.Fatalf("RunDeployEndpoints() capability error = %#v, %v", capabilityErr, err)
	}
}

func TestPackageOwnedReadinessRunsForNewRegistryKindWithoutC9sRegistration(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "readiness-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": "readiness-test", "image": "example/future:1",
	})
	input.Interfaces = []clabernetesinternaldeviceplan.InterfaceInput{{
		ID: "interface-a", NodeID: "node-a", Name: "eth1", LinkID: "link-a",
		Connectivity: "same-pod",
	}}
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-readiness-v1",
	}

	plan, err := adapter.Plan(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	if !containsImportedReadinessAction(plan.Actions, plan.Containers[0].ID) {
		t.Fatalf("package readiness plan action = %#v", plan.Actions)
	}

	if err = adapter.CheckReadiness(
		context.Background(), input, *plan, plan.Containers[0].ID, t.TempDir(),
	); err != nil {
		t.Fatal(err)
	}

	input.Interfaces = nil

	plan, err = adapter.Plan(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	if err = adapter.CheckReadiness(
		context.Background(), input, *plan, plan.Containers[0].ID, t.TempDir(),
	); err == nil || !strings.Contains(err.Error(), "imported readiness hook is not healthy") {
		t.Fatalf("CheckReadiness() error = %v", err)
	}
}

func TestPackageOwnedSaveRunsForNewRegistryKindWithoutC9sRegistration(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "save-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": "save-test", "image": "example/future:1",
	})
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "package-save-v1",
	}

	plan, err := adapter.Plan(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	if !containsImportedSaveAction(plan.Actions, plan.Containers[0].ID) {
		t.Fatalf("package save plan action = %#v", plan.Actions)
	}

	artifactRoot := t.TempDir()

	nodeRoot := filepath.Join(
		artifactRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Nodes[0].ID),
	)
	if err = os.MkdirAll(nodeRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	runtime, err := clabernetesinternaldirectruntime.NewImportedApplicationRuntime(
		input,
		*plan,
		plan.Containers[0].ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if err = adapter.RunSave(
		context.Background(),
		input,
		*plan,
		plan.Containers[0].ID,
		artifactRoot,
		runtime,
	); err != nil {
		t.Fatal(err)
	}

	//nolint:gosec // test-controlled path.
	saved, err := os.ReadFile(
		filepath.Join(nodeRoot, "saved.conf"),
	) //nolint:gosec // test-controlled path.
	if err != nil || string(saved) != "package-owned-save" {
		t.Fatalf("package save output = %q, %v", saved, err)
	}
}

func containsImportedReadinessAction(
	actions []clabernetesinternaldeviceplan.Action,
	containerID string,
) bool {
	for _, action := range actions {
		if action.Kind == clabernetesinternaldeviceplan.ActionImportedReadiness &&
			action.Phase == clabernetesinternaldeviceplan.PhaseReadiness &&
			action.ImportedReadiness != nil && action.Target.ContainerID == containerID {
			return true
		}
	}

	return false
}

func containsImportedPostDeployAction(
	actions []clabernetesinternaldeviceplan.Action,
	containerID string,
) bool {
	for _, action := range actions {
		if action.Kind == clabernetesinternaldeviceplan.ActionImportedPostDeploy &&
			action.Phase == clabernetesinternaldeviceplan.PhasePostStart &&
			action.ImportedPostDeploy != nil && action.Target.ContainerID == containerID {
			return true
		}
	}

	return false
}

func containsImportedSaveAction(
	actions []clabernetesinternaldeviceplan.Action,
	containerID string,
) bool {
	for _, action := range actions {
		if action.Kind == clabernetesinternaldeviceplan.ActionSave &&
			action.Phase == clabernetesinternaldeviceplan.PhaseSave && action.Save != nil &&
			action.Save.Method == clabernetesinternaldeviceplan.SaveMethodImported &&
			action.Target.ContainerID == containerID {
			return true
		}
	}

	return false
}

func hasGeneratedArtifact(
	artifacts []clabernetesinternaldeviceplan.GeneratedArtifact,
	path string,
) bool {
	for _, artifact := range artifacts {
		if artifact.Path == path {
			return true
		}
	}

	return false
}

func TestAdapterConfinesAndNormalizesImportedInitializerWorkspace(t *testing.T) {
	t.Parallel()

	evaluation, err := (clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t),
		Revision: "workspace-v1",
	}).Evaluate(context.Background(), singleNodeInput(syntheticKind, "example/future:1"))
	if err != nil {
		t.Fatal(err)
	}

	node := evaluation.Nodes[0]
	for _, value := range append(node.Config.Binds, node.Config.Env["IMPORTED_WORKSPACE"]) {
		if strings.Contains(value, "clabernetes-device-plan-") ||
			!strings.Contains(value, "/clabernetes/plan/node-a") {
			t.Fatalf("workspace path was not normalized: %q", value)
		}
	}
}

func TestAdapterRequiresExplicitImageMetadata(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Images = nil
	_, err := (clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t),
		Revision: "test-adapter",
	}).Evaluate(context.Background(), input)

	var planningErr *clabernetesinternaldeviceplan.Error
	if !errors.As(err, &planningErr) ||
		planningErr.Code != clabernetesinternaldeviceplan.ErrorMissingInput ||
		planningErr.Behavior != "runtime.InspectImage" {
		t.Fatalf("Evaluate() error = %#v, want missing image metadata diagnostic", err)
	}
}

func TestAdapterSuppliesDigestVerifiedPayloadPathToImportedHooks(t *testing.T) {
	t.Parallel()

	content := []byte("startup from explicit object\n")
	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "payload-workspace-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]any{
		"kind": syntheticKind, "type": "payload-workspace-test",
		"image": "example/future:1", "startup-config": "/inputs/startup.cfg",
	})
	input.Payloads = []clabernetesinternaldeviceplan.PayloadInput{{
		ID: "startup-input", NodeID: "node-a", Kind: clabernetesinternaldeviceplan.PayloadConfigMap,
		Reference: "lab/device-config:startup.cfg", Digest: clabernetesinternaldeviceplan.Digest(content),
		Destination: "/inputs/startup.cfg", Mode: 0o444,
	}}
	payloadRoot := t.TempDir()

	sourceRoot := filepath.Join(
		payloadRoot,
		clabernetesinternaldeviceplan.ArtifactNodeDirectory(input.Payloads[0].ID),
	)
	if err := os.MkdirAll(sourceRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(sourceRoot, "source"), content, 0o444); err != nil { //nolint:gosec // test fixture permissions.
		t.Fatal(err)
	}

	evaluation, err := (clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "payload-workspace-v1",
		PayloadRoot: payloadRoot,
	}).Evaluate(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	artifact := "generated/payload-derived.conf"
	if !hasGeneratedArtifact(evaluation.Nodes[0].GeneratedArtifacts, artifact) {
		t.Fatalf(
			"imported payload-derived artifact is absent: %#v",
			evaluation.Nodes[0].GeneratedArtifacts,
		)
	}

	input.Payloads[0].Digest = clabernetesinternaldeviceplan.Digest([]byte("different"))
	_, err = (clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "payload-workspace-v1",
		PayloadRoot: payloadRoot,
	}).Evaluate(context.Background(), input)

	var planningErr *clabernetesinternaldeviceplan.Error
	if !errors.As(err, &planningErr) ||
		planningErr.Code != clabernetesinternaldeviceplan.ErrorInvariant ||
		planningErr.Behavior != "payload-workspace" {
		t.Fatalf("payload digest drift error = %#v", err)
	}
}

func TestImageDiscoverySurfacesPackageImageWhenInitInspectsMissingMetadata(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Images = nil

	discovery, err := (clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t),
		Revision: "two-phase-image-discovery",
	}).DiscoverImages(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	if len(discovery.Images) != 1 || discovery.Images[0].NodeID != "node-a" ||
		discovery.Images[0].SourceReference != "example/future:1" {
		t.Fatalf("two-phase image discovery = %#v", discovery.Images)
	}
}

func TestImageDiscoveryRetriesMetadataGatedImportedInitializationWithoutKindDispatch(t *testing.T) {
	t.Parallel()

	input := singleNodeInput(syntheticKind, "example/future:1")
	input.Nodes[0].Type = "metadata-gated-test"
	input.Nodes[0].Definition = mustJSON(t, map[string]string{
		"kind": syntheticKind, "type": "metadata-gated-test", "image": "example/future:1",
	})
	input.Images = nil
	adapter := clabernetesinternaldeviceplan.Adapter{
		Registry: newSyntheticRegistry(t), Revision: "metadata-gated-discovery",
	}

	discovery, err := adapter.DiscoverImages(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	if len(discovery.Images) != 1 || discovery.Images[0].SourceReference != "example/future:1" {
		t.Fatalf("missing metadata requirements = %#v", discovery.Images)
	}

	input.Images = []clabernetesinternaldeviceplan.ImageInput{{
		NodeID: "node-a", Role: discovery.Images[0].Role,
		SourceReference: "example/future:1",
		DigestReference: "example/future@sha256:" + strings.Repeat("a", 64),
		Platform:        clabernetesinternaldeviceplan.Platform{OS: "linux", Architecture: "amd64"},
		Config: clabernetesinternaldeviceplan.ImageConfig{
			Labels: []clabernetesinternaldeviceplan.KeyValue{{
				Name: "required", Value: "true",
			}},
		},
	}}

	discovery, err = adapter.DiscoverImages(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}

	if len(discovery.Images) != 1 || discovery.Images[0].Role != "image" {
		t.Fatalf("package-owned image roles after metadata = %#v", discovery.Images)
	}
}

func singleNodeInput(kind, image string) clabernetesinternaldeviceplan.Input {
	return clabernetesinternaldeviceplan.Input{
		SchemaVersion: clabernetesinternaldeviceplan.SchemaVersion,
		TopologyName:  "test-topology",
		Compatibility: testCompatibility(),
		Nodes: []clabernetesinternaldeviceplan.NodeInput{{
			ID: "node-a", Name: "router", Kind: kind,
			Definition: []byte(`{"kind":"` + kind + `","image":"` + image + `"}`),
		}},
		Images: []clabernetesinternaldeviceplan.ImageInput{{
			NodeID: "node-a", SourceReference: image,
			DigestReference: image + "@sha256:" + strings.Repeat("a", 64),
			Platform: clabernetesinternaldeviceplan.Platform{
				OS:           "linux",
				Architecture: "amd64",
			},
		}},
	}
}
