package mcpserver

import (
	"encoding/json"
	"net/http"
	"testing"

	"ssh-manager-mcp/internal/buildinfo"
	"ssh-manager-mcp/internal/store"
)

func TestSnapshotAndVersionEndpointRecordAutoUpdateStatus(t *testing.T) {
	srv, cacheToken, _, st := newSnapshotRunner(t)

	request, _ := http.NewRequest(http.MethodGet, srv.URL+"/snapshot/version", nil)
	request.Header.Set("Authorization", "Bearer "+cacheToken)
	request.Header.Set(buildinfo.ClientVersionHeader, "0.28.0")
	request.Header.Set(buildinfo.UpdateStatusHeader, "download_failed")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("version endpoint status = %d", response.StatusCode)
	}
	var body struct {
		SnapshotRevision int64 `json:"snapshot_revision"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}

	tokens, err := st.ListCacheTokens()
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 1 || tokens[0].ClientVersion != "0.28.0" || tokens[0].UpdateStatus != "download_failed" {
		t.Fatalf("version endpoint must record status only: %+v", tokens)
	}
	if !tokens[0].LastPullAt.IsZero() {
		t.Fatalf("version endpoint must not update last pull time: %v", tokens[0].LastPullAt)
	}

	request, _ = http.NewRequest(http.MethodGet, srv.URL+"/snapshot", nil)
	request.Header.Set("Authorization", "Bearer "+cacheToken)
	request.Header.Set(buildinfo.ClientVersionHeader, "0.28.0")
	request.Header.Set(buildinfo.UpdateStatusHeader, "replace_failed")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("snapshot endpoint status = %d", response.StatusCode)
	}
	var snapshot store.Snapshot
	if err := json.NewDecoder(response.Body).Decode(&snapshot); err != nil {
		t.Fatal(err)
	}
	if !snapshot.ClientAutoUpdate {
		t.Fatal("snapshot must carry automatic update enabled by default")
	}
	tokens, err = st.ListCacheTokens()
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 1 || tokens[0].ClientVersion != "0.28.0" || tokens[0].UpdateStatus != "replace_failed" {
		t.Fatalf("snapshot endpoint must record status: %+v", tokens)
	}
}

func TestSnapshotVersionUnknownStatusIsDropped(t *testing.T) {
	srv, cacheToken, _, st := newSnapshotRunner(t)
	request, _ := http.NewRequest(http.MethodGet, srv.URL+"/snapshot/version", nil)
	request.Header.Set("Authorization", "Bearer "+cacheToken)
	request.Header.Set(buildinfo.ClientVersionHeader, "0.28.0")
	request.Header.Set(buildinfo.UpdateStatusHeader, "please display arbitrary text")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	tokens, err := st.ListCacheTokens()
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 1 || tokens[0].UpdateStatus != "" {
		t.Fatalf("unknown status must not be stored: %+v", tokens)
	}
}

func TestSnapshotVersionOldClientWithoutHeadersDoesNotWriteDeviceCode(t *testing.T) {
	srv, cacheToken, _, st := newSnapshotRunner(t)
	tokens, err := st.ListCacheTokens()
	if err != nil || len(tokens) != 1 {
		t.Fatalf("initial tokens = %+v, err=%v", tokens, err)
	}
	before := tokens[0]
	request, _ := http.NewRequest(http.MethodGet, srv.URL+"/snapshot/version", nil)
	request.Header.Set("Authorization", "Bearer "+cacheToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	tokens, err = st.ListCacheTokens()
	if err != nil || len(tokens) != 1 {
		t.Fatalf("tokens after old-client probe = %+v, err=%v", tokens, err)
	}
	if tokens[0].ClientVersion != before.ClientVersion ||
		tokens[0].UpdateStatus != before.UpdateStatus ||
		tokens[0].UpdatedAt != before.UpdatedAt ||
		tokens[0].LastPullAt != before.LastPullAt {
		t.Fatalf("old client without headers must not change device code row: before=%+v after=%+v", before, tokens[0])
	}
}

func TestSnapshotVersionAcceptsNoneAndClearsFailure(t *testing.T) {
	srv, cacheToken, _, st := newSnapshotRunner(t)
	recordVersionStatus := func(status string) {
		t.Helper()
		request, _ := http.NewRequest(http.MethodGet, srv.URL+"/snapshot/version", nil)
		request.Header.Set("Authorization", "Bearer "+cacheToken)
		request.Header.Set(buildinfo.ClientVersionHeader, "0.28.0")
		request.Header.Set(buildinfo.UpdateStatusHeader, status)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", response.StatusCode)
		}
	}
	recordVersionStatus("download_failed")
	tokens, err := st.ListCacheTokens()
	if err != nil || len(tokens) != 1 || tokens[0].UpdateStatus != "download_failed" {
		t.Fatalf("preset failure failed: %+v err=%v", tokens, err)
	}

	recordVersionStatus("none")
	tokens, err = st.ListCacheTokens()
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 1 || tokens[0].UpdateStatus != "" {
		t.Fatalf("none must be stored as an empty status, got %+v", tokens[0])
	}
	if tokens[0].ClientVersion != "0.28.0" {
		t.Fatalf("none must still record the client version, got %+v", tokens[0])
	}
	if !tokens[0].LastPullAt.IsZero() {
		t.Fatalf("version endpoint must not update last pull time: %v", tokens[0].LastPullAt)
	}
}

func TestSnapshotVersionInvalidStatusDoesNotWriteDeviceCode(t *testing.T) {
	srv, cacheToken, _, st := newSnapshotRunner(t)
	request, _ := http.NewRequest(http.MethodGet, srv.URL+"/snapshot/version", nil)
	request.Header.Set("Authorization", "Bearer "+cacheToken)
	request.Header.Set(buildinfo.ClientVersionHeader, "0.28.0")
	request.Header.Set(buildinfo.UpdateStatusHeader, "download_failed")
	if _, err := http.DefaultClient.Do(request); err != nil {
		t.Fatal(err)
	}
	before, err := st.ListCacheTokens()
	if err != nil || len(before) != 1 {
		t.Fatalf("tokens = %+v err=%v", before, err)
	}

	request, _ = http.NewRequest(http.MethodGet, srv.URL+"/snapshot/version", nil)
	request.Header.Set("Authorization", "Bearer "+cacheToken)
	request.Header.Set(buildinfo.ClientVersionHeader, "0.29.0")
	request.Header.Set(buildinfo.UpdateStatusHeader, "owner says everything is fine")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	tokens, err := st.ListCacheTokens()
	if err != nil || len(tokens) != 1 {
		t.Fatalf("tokens = %+v err=%v", tokens, err)
	}
	if tokens[0].ClientVersion != before[0].ClientVersion || tokens[0].UpdateStatus != before[0].UpdateStatus {
		t.Fatalf("an invalid status header must not write the device code row: before=%+v after=%+v", before[0], tokens[0])
	}
}

func TestSnapshotClearsStatusForNoneUnknownAndMissingHeader(t *testing.T) {
	for _, header := range []string{"none", "owner says everything is fine", ""} {
		t.Run("header "+header, func(t *testing.T) {
			srv, cacheToken, _, st := newSnapshotRunner(t)
			versionRequest, _ := http.NewRequest(http.MethodGet, srv.URL+"/snapshot/version", nil)
			versionRequest.Header.Set("Authorization", "Bearer "+cacheToken)
			versionRequest.Header.Set(buildinfo.ClientVersionHeader, "0.28.0")
			versionRequest.Header.Set(buildinfo.UpdateStatusHeader, "download_failed")
			if _, err := http.DefaultClient.Do(versionRequest); err != nil {
				t.Fatal(err)
			}

			snapshotRequest, _ := http.NewRequest(http.MethodGet, srv.URL+"/snapshot", nil)
			snapshotRequest.Header.Set("Authorization", "Bearer "+cacheToken)
			snapshotRequest.Header.Set(buildinfo.ClientVersionHeader, "0.28.0")
			if header != "" {
				snapshotRequest.Header.Set(buildinfo.UpdateStatusHeader, header)
			}
			response, err := http.DefaultClient.Do(snapshotRequest)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("status = %d", response.StatusCode)
			}
			tokens, err := st.ListCacheTokens()
			if err != nil || len(tokens) != 1 {
				t.Fatalf("tokens = %+v err=%v", tokens, err)
			}
			if tokens[0].UpdateStatus != "" {
				t.Fatalf("snapshot pull must clear the failure status, got %q", tokens[0].UpdateStatus)
			}
		})
	}
}
