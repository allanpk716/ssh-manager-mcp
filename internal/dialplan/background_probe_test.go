package dialplan

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ssh-manager-mcp/internal/clientcache"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/proberesults"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
)

func TestBackgroundDialProbeRunsOncePerServerEntry(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("APPDATA", configRoot)
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv("SSHMGR_CONFIG_ROOT", configRoot)
	t.Setenv("SSHMGR_CACHE_DIR", "")
	storePath := filepath.Join(t.TempDir(), "store.db")
	t.Setenv("SSHMGR_STORE", storePath)
	key, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storePath, key)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	origin, err := st.AddDevice("本机", "", "")
	if err != nil {
		t.Fatal(err)
	}
	target, err := st.AddDevice("目标服务器", "", "")
	if err != nil {
		t.Fatal(err)
	}
	added, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "目标 SSH", Host: "192.0.2.10", Port: 22, User: "u", AuthMethod: models.AuthPassword,
	}, nil, nil, target.Name)
	if err != nil {
		t.Fatal(err)
	}
	server, err := st.GetServer(added.ServerID)
	if err != nil {
		t.Fatal(err)
	}

	instanceDirectory, err := clientcache.DirectoryFor("agent")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(instanceDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(map[string]string{"device_id": origin.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(instanceDirectory, "cache.meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}

	calls := make(chan string, 4)
	previousDial := backgroundDialProbeDial
	backgroundDialProbeDial = func(context.Context, string, int) (time.Duration, error) {
		calls <- "dial"
		return time.Millisecond, nil
	}
	backgroundDialProbeMu.Lock()
	backgroundDialProbeLast = make(map[string]time.Time)
	backgroundDialProbeMu.Unlock()
	defer func() {
		backgroundDialProbeDial = previousDial
		backgroundDialProbeMu.Lock()
		backgroundDialProbeLast = make(map[string]time.Time)
		backgroundDialProbeMu.Unlock()
	}()

	candidates := []sshbroker.DialAddress{
		{NetworkName: "家A局域网", Address: "192.0.2.10", Source: sshbroker.DialAddressPhysical},
		{NetworkName: "公司局域网", Address: "192.0.2.20", Source: sshbroker.DialAddressLinked},
		{Address: "198.51.100.10", Source: sshbroker.DialAddressFallback},
	}
	source := NewStoreSource(st, "agent")
	source.ProbeAfterSuccessfulDial(server, candidates)
	for count := 0; count < len(candidates); count++ {
		select {
		case <-calls:
		case <-time.After(2 * time.Second):
			t.Fatal("background dial probe did not run for every candidate")
		}
	}
	resultsFile := proberesults.NewFileProbeResults(filepath.Join(instanceDirectory, "probe-results.json"))
	deadline := time.Now().Add(2 * time.Second)
	for {
		observations, listErr := resultsFile.List(origin.ID, target.ID)
		if listErr != nil {
			t.Fatal(listErr)
		}
		foundLogin := false
		for _, observation := range observations {
			if observation.Network == models.LoginAddressObservationNetwork &&
				observation.Address == "198.51.100.10" && observation.OK {
				foundLogin = true
			}
		}
		if len(observations) == len(candidates) && foundLogin {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("后台测速应测登录地址并保存到固定标识下：%+v", observations)
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	source.ProbeAfterSuccessfulDial(server, candidates)
	select {
	case extra := <-calls:
		t.Fatalf("background dial probe ran again: %s", extra)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestBackgroundDialProbeRerunsWhenAnyCandidateLacksFreshProbe(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("APPDATA", configRoot)
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv("SSHMGR_CONFIG_ROOT", configRoot)
	t.Setenv("SSHMGR_CACHE_DIR", "")
	storePath := filepath.Join(t.TempDir(), "store.db")
	t.Setenv("SSHMGR_STORE", storePath)
	key, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storePath, key)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	origin, err := st.AddDevice("本机", "", "")
	if err != nil {
		t.Fatal(err)
	}
	target, err := st.AddDevice("目标服务器", "", "")
	if err != nil {
		t.Fatal(err)
	}
	added, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "目标 SSH", Host: "192.0.2.10", Port: 22, User: "u", AuthMethod: models.AuthPassword,
	}, nil, nil, target.Name)
	if err != nil {
		t.Fatal(err)
	}
	server, err := st.GetServer(added.ServerID)
	if err != nil {
		t.Fatal(err)
	}

	instanceDirectory, err := clientcache.DirectoryFor("agent")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(instanceDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(map[string]string{"device_id": origin.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(instanceDirectory, "cache.meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}

	candidates := []sshbroker.DialAddress{
		{NetworkName: "家A局域网", Address: "192.0.2.10", Source: sshbroker.DialAddressPhysical},
		{NetworkName: "公司局域网", Address: "192.0.2.20", Source: sshbroker.DialAddressLinked},
		{Address: "198.51.100.10", Source: sshbroker.DialAddressFallback},
	}
	resultsFile := proberesults.NewFileProbeResults(filepath.Join(instanceDirectory, "probe-results.json"))
	if err := resultsFile.Record(proberesults.Observation{
		OriginDeviceID: origin.ID, TargetDeviceID: target.ID,
		Network: "家A局域网", Address: "192.0.2.10", Port: 22,
		OK: true, Duration: 2 * time.Millisecond, ObservedAt: time.Now().Add(-time.Minute),
		Source: proberesults.SourceProbe,
	}); err != nil {
		t.Fatal(err)
	}

	calls := make(chan string, 4)
	previousDial := backgroundDialProbeDial
	backgroundDialProbeDial = func(context.Context, string, int) (time.Duration, error) {
		calls <- "dial"
		return time.Millisecond, nil
	}
	backgroundDialProbeMu.Lock()
	backgroundDialProbeLast = make(map[string]time.Time)
	backgroundDialProbeMu.Unlock()
	defer func() {
		backgroundDialProbeDial = previousDial
		backgroundDialProbeMu.Lock()
		backgroundDialProbeLast = make(map[string]time.Time)
		backgroundDialProbeMu.Unlock()
	}()

	// 只有一个候选有新鲜测速：缺任何一个都重测全部。
	source := NewStoreSource(st, "agent")
	source.ProbeAfterSuccessfulDial(server, candidates)
	for count := 0; count < len(candidates); count++ {
		select {
		case <-calls:
		case <-time.After(2 * time.Second):
			t.Fatal("缺一个候选的新鲜测速时，后台测速应重测全部候选")
		}
	}
	// 等两条观察都写入文件，再验证「每个候选都有新鲜测速」会跳过。
	deadline := time.Now().Add(2 * time.Second)
	for {
		observations, err := resultsFile.List(origin.ID, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(observations) >= len(candidates) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("后台测速没有写全观察：%+v", observations)
		}
		time.Sleep(5 * time.Millisecond)
	}
	backgroundDialProbeMu.Lock()
	backgroundDialProbeLast = make(map[string]time.Time)
	backgroundDialProbeMu.Unlock()
	source.ProbeAfterSuccessfulDial(server, candidates)
	select {
	case extra := <-calls:
		t.Fatalf("每个候选都有新鲜测速时不应再测速：%s", extra)
	case <-time.After(200 * time.Millisecond):
	}
}
