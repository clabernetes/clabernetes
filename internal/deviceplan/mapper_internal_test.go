package deviceplan

import (
	"testing"

	clabtypes "github.com/srl-labs/containerlab/types"
)

func TestManagementDeviceInterfacePrefersDeclaredLinuxPort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mgtIntf string
		env     map[string]string
		want    string
	}{
		{
			name:    "kind device-visible name overridden by Linux port",
			mgtIntf: "Management0",
			env:     map[string]string{managementInterfaceEnvironment: "eth0"},
			want:    "eth0",
		},
		{
			name:    "evaluated interface name without Linux port contract",
			mgtIntf: "mgmt0",
			want:    "mgmt0",
		},
		{
			name: "primary interface default",
			want: "eth0",
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			node := EvaluatedNode{Config: &clabtypes.NodeConfig{
				MgmtIntf: testCase.mgtIntf,
				Env:      testCase.env,
			}}

			if got := managementDeviceInterface(&node); got != testCase.want {
				t.Fatalf("managementDeviceInterface() = %q, want %q", got, testCase.want)
			}
		})
	}
}
