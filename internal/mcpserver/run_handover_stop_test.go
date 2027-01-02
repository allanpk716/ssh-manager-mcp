package mcpserver

import (
	"testing"
	"time"
)

type recordingAutoUpdateController struct {
	stopCalled chan struct{}
}

func (c *recordingAutoUpdateController) Trigger() {}

func (c *recordingAutoUpdateController) Stop() {
	close(c.stopCalled)
}

func (c *recordingAutoUpdateController) FailureText() string { return "" }

func TestAutoUpdateHandoverStopDoesNotBlockOnBackgroundStop(t *testing.T) {
	stopStarted := make(chan struct{})
	stopRelease := make(chan struct{})
	onHandover := autoUpdateHandoverStop(nil, func() {
		close(stopStarted)
		<-stopRelease
	})
	begin := time.Now()
	onHandover()
	if elapsed := time.Since(begin); elapsed > 100*time.Millisecond {
		t.Fatalf("OnHandover 不得被后台停止阻塞，耗时 %v", elapsed)
	}
	select {
	case <-stopStarted:
	case <-time.After(time.Second):
		t.Fatal("后台停止没有被发起")
	}
	close(stopRelease)
}

func TestAutoUpdateHandoverStopFallsBackToController(t *testing.T) {
	controller := &recordingAutoUpdateController{stopCalled: make(chan struct{})}
	onHandover := autoUpdateHandoverStop(controller, nil)
	onHandover()
	select {
	case <-controller.stopCalled:
	case <-time.After(time.Second):
		t.Fatal("没有后台停止函数时必须停止自动升级控制器")
	}
}
