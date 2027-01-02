package ops

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestUpdateRecommendedVersionWithoutLeadingVWorks(t *testing.T) {
	site.baseURL(t)
	site.addRelease(t, "v0.2.0", testBinaryPayload(t))
	site.setLatest(t, "v0.3.0")
	withStagedVersion(t, "0.2.0")
	_, self, _ := writeFakeSelf(t)

	service := NewUpdateService(UpdateDependencies{
		SelfPath:       func() (string, error) { return self, nil },
		CurrentVersion: func() string { return "0.1.0" },
		ClientState: func(string) (UpdateClientState, error) {
			return UpdateClientState{IsClient: true, RecommendedVersion: "0.2.0"}, nil
		},
	})

	status, err := service.Check(context.Background(), "")
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if status.TargetVersion != "v0.2.0" || !status.CanUpgrade {
		t.Fatalf("check status = %+v", status)
	}

	result, err := service.Run(context.Background(), UpdateRunRequest{
		Instance: "", Source: CLISource(), Output: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !result.Replaced || result.TargetVersion != "v0.2.0" {
		t.Fatalf("run result = %+v", result)
	}
}

func TestUpdateApplyRecommendedVersionWithoutLeadingVWorks(t *testing.T) {
	site.baseURL(t)
	site.addRelease(t, "v0.2.0", testBinaryPayload(t))
	site.setLatest(t, "v0.3.0")
	withStagedVersion(t, "0.2.0")
	_, self, _ := writeFakeSelf(t)

	service := NewUpdateService(UpdateDependencies{
		SelfPath:       func() (string, error) { return self, nil },
		CurrentVersion: func() string { return "0.1.0" },
		ClientState: func(string) (UpdateClientState, error) {
			return UpdateClientState{IsClient: true, RecommendedVersion: "0.2.0"}, nil
		},
	})
	result, err := service.Apply(context.Background(), UpdateApplyRequest{Source: CLISource()})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if result.NewVersion != "v0.2.0" {
		t.Fatalf("apply result = %+v", result)
	}
}

func TestUpdateRunBridgeSelfTestFailureLeavesBinaryUnchanged(t *testing.T) {
	site.baseURL(t)
	site.addRelease(t, "v0.2.0", testBinaryPayload(t))
	site.setLatest(t, "v0.2.0")
	withStagedVersion(t, "0.2.0")
	_, self, original := writeFakeSelf(t)

	service := NewUpdateService(UpdateDependencies{
		SelfPath:       func() (string, error) { return self, nil },
		CurrentVersion: func() string { return "0.1.0" },
		ClientState:    func(string) (UpdateClientState, error) { return UpdateClientState{}, nil },
	})
	_, err := service.Run(context.Background(), UpdateRunRequest{
		Source:         CLISource(),
		Output:         func(string, ...any) {},
		BridgeSelfTest: func(context.Context, string, string) error { return errors.New("self test refused") },
	})
	var updateErr *UpdateError
	if !errors.As(err, &updateErr) || updateErr.Step != UpdateStepSelfTest {
		t.Fatalf("self-test failure should be reported, got %v", err)
	}
	kept, readErr := os.ReadFile(self)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(kept) != string(original) {
		t.Fatal("failed self test must not replace the binary")
	}
	if !strings.Contains(err.Error(), "self test refused") {
		t.Fatalf("error should carry the self-test reason: %v", err)
	}
}
