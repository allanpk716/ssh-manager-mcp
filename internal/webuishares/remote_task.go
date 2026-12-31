package webuishares

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"ssh-manager-mcp/internal/sharemanage"
	"ssh-manager-mcp/internal/sharemount"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

type shareRemoteTaskStore struct {
	open         func() (*store.Store, func(), error)
	tasks        *shareTaskTable[webui.ShareRemoteTaskStatus]
	checkMu      sync.Mutex
	latestChecks map[string][]webui.ShareCheckResult
}

// RemoteTasksFromStore 返回绑定存储打开函数的共享存储远端任务视图。任
// 务只保存在当前进程内存里，后台执行时重新打开存储，避免长期占用句柄。
func RemoteTasksFromStore(
	open func() (*store.Store, func(), error),
) webui.ShareRemoteTasksWithLatestChecks {
	return RemoteTasksFromStoreWithContext(open, context.Background())
}

// RemoteTasksFromStoreWithContext 与 RemoteTasksFromStore 相同，并让任务
// 继承 Web UI 服务的关闭上下文。
func RemoteTasksFromStoreWithContext(
	open func() (*store.Store, func(), error), ctx context.Context,
) webui.ShareRemoteTasksWithLatestChecks {
	return &shareRemoteTaskStore{
		open: open,
		tasks: newShareTaskTable(
			ctx, cloneShareRemoteTaskStatus,
			func(task *webui.ShareRemoteTaskStatus) bool { return shareTaskFinished(task.State) },
		),
		latestChecks: map[string][]webui.ShareCheckResult{},
	}
}

func cloneShareRemoteTaskStatus(task *webui.ShareRemoteTaskStatus) *webui.ShareRemoteTaskStatus {
	status := *task
	status.CheckResult = append([]webui.ShareCheckResult(nil), task.CheckResult...)
	if task.MountResult != nil {
		result := *task.MountResult
		result.Notices = append([]string(nil), task.MountResult.Notices...)
		status.MountResult = &result
	}
	return &status
}

func (s *shareRemoteTaskStore) StartShareRemoteTask(
	request webui.ShareRemoteTaskRequest,
) (string, error) {
	switch request.Operation {
	case webui.ShareRemoteOperationCheck, webui.ShareRemoteOperationMount:
	default:
		return "", fmt.Errorf("未知的共享存储远端操作：%s", request.Operation)
	}
	if request.ShareID == "" {
		return "", fmt.Errorf("共享存储标识不能为空")
	}
	if request.Operation == webui.ShareRemoteOperationMount && request.ServerID == "" {
		return "", fmt.Errorf("服务器标识不能为空")
	}
	id, err := newShareTaskID()
	if err != nil {
		return "", err
	}
	task := &webui.ShareRemoteTaskStatus{
		ID: id, Operation: request.Operation, ShareID: request.ShareID,
		ServerID: request.ServerID, State: webui.ShareTaskRunning,
	}
	s.tasks.register(id, task)
	s.tasks.launch(task, func(task *webui.ShareRemoteTaskStatus, ctx context.Context) {
		s.run(task, request, ctx)
	})
	return id, nil
}

func (s *shareRemoteTaskStore) ShareRemoteTaskStatus(
	taskID string,
) (*webui.ShareRemoteTaskStatus, bool) {
	return s.tasks.status(taskID)
}

// LatestShareCheck 返回一处共享存储最近一次完成的现场探测或残留检查结
// 果。结果只保存在当前进程内存里，进程重启后需要重新检查。
func (s *shareRemoteTaskStore) LatestShareCheck(shareID string) ([]webui.ShareCheckResult, bool) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	results, ok := s.latestChecks[shareID]
	if !ok {
		return nil, false
	}
	return append([]webui.ShareCheckResult(nil), results...), true
}

// RecordShareCheckResult 把一台服务器的现场结论合并进一处共享存储的最近
// 现场状态。已有同标识服务器时覆盖旧结论，避免清理完成后详情页继续使用
// 过期证据。
func (s *shareRemoteTaskStore) RecordShareCheckResult(
	shareID string, result webui.ShareCheckResult,
) {
	if shareID == "" || result.ServerID == "" {
		return
	}
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	s.recordLatestShareCheckLocked(shareID, result)
}

func (s *shareRemoteTaskStore) run(
	task *webui.ShareRemoteTaskStatus, request webui.ShareRemoteTaskRequest, ctx context.Context,
) {
	switch request.Operation {
	case webui.ShareRemoteOperationCheck:
		s.runCheck(task, request, ctx)
	case webui.ShareRemoteOperationMount:
		s.runMount(task, request, ctx)
	}
}

func (s *shareRemoteTaskStore) runCheck(
	task *webui.ShareRemoteTaskStatus, request webui.ShareRemoteTaskRequest, ctx context.Context,
) {
	var report *sharemanage.CheckReport
	err := withStore(s.open, func(st *store.Store) error {
		var operationErr error
		report, operationErr = sharemanage.New(st).Check(ctx, sharemanage.CheckRequest{
			Share: request.ShareID,
		})
		return operationErr
	})
	if err != nil {
		s.tasks.update(task.ID, func(task *webui.ShareRemoteTaskStatus) {
			task.State = webui.ShareTaskError
			task.Message = "现场探测失败，请稍后重试。"
		})
		return
	}
	results := make([]webui.ShareCheckResult, 0, len(report.Servers))
	for _, result := range report.Servers {
		results = append(results, webui.ShareCheckResult{
			ServerID: result.ServerID, ServerName: result.ServerName,
			System: result.System, Status: result.Status, Reason: result.Reason,
			Notice: result.Notice, Managed: result.Managed, Version: result.Version,
			Restricted: result.Restricted,
			ObservedAt: result.ObservedAt.Format(time.RFC3339),
		})
	}
	s.checkMu.Lock()
	s.replaceLatestShareChecks(request.ShareID, results)
	s.checkMu.Unlock()
	s.tasks.update(task.ID, func(task *webui.ShareRemoteTaskStatus) {
		task.State = webui.ShareTaskDone
		task.ShareName = report.ShareName
		task.CheckResult = results
	})
}

// replaceLatestShareChecks 用一次按共享的现场探测覆盖被探测服务器的旧结
// 论，并保留这次没有探测的服务器条目。可挂载范围移除后，现场探测只检查
// 仍在范围内的服务器，不能因此丢掉范围外服务器的残留检查登记。
func (s *shareRemoteTaskStore) replaceLatestShareChecks(
	shareID string, results []webui.ShareCheckResult,
) {
	checked := make(map[string]bool, len(results))
	for _, result := range results {
		checked[result.ServerID] = true
	}
	merged := append([]webui.ShareCheckResult(nil), results...)
	for _, oldResult := range s.latestChecks[shareID] {
		if !checked[oldResult.ServerID] {
			merged = append(merged, oldResult)
		}
	}
	s.latestChecks[shareID] = merged
}

func (s *shareRemoteTaskStore) runMount(
	task *webui.ShareRemoteTaskStatus, request webui.ShareRemoteTaskRequest, ctx context.Context,
) {
	var result *sharemanage.MountResult
	err := withStore(s.open, func(st *store.Store) error {
		var operationErr error
		result, operationErr = sharemanage.New(st).Mount(ctx, sharemanage.MountRequest{
			Share: request.ShareID, Server: request.ServerID,
			Source: sharemanage.WebUISource(request.Source.RemoteAddress),
		})
		return operationErr
	})
	if err != nil {
		s.tasks.update(task.ID, func(task *webui.ShareRemoteTaskStatus) {
			task.State = webui.ShareTaskError
			task.Help, task.TechnicalDetail = shareMountFailureHelp(err)
		})
		return
	}
	s.tasks.update(task.ID, func(task *webui.ShareRemoteTaskStatus) {
		task.State = webui.ShareTaskDone
		task.ShareName = result.ShareName
		task.MountResult = &webui.ShareMountResult{
			ShareName: result.ShareName, ServerID: result.ServerID,
			ServerName: result.ServerName, Version: result.Version,
			MountPoint: result.MountPoint, Network: result.Network,
			NetworkSequence: result.NetworkSequence, Action: result.Action,
			Notices: append([]string(nil), result.Notices...),
		}
	})
	s.recordLatestMount(request.ShareID, result)
}

// shareMountFailureHelp 把挂载失败分成「怎么处理」和「技术细节」。技术细
// 节可能包含远端命令输出，但不含共享密码；页面把它收进折叠区。
func shareMountFailureHelp(err error) (string, string) {
	technical := ""
	if err != nil {
		technical = err.Error()
	}
	var failure *sharemount.MountFailure
	if !errors.As(err, &failure) {
		return "挂载失败。请稍后重试；需要排查时展开技术细节。", technical
	}
	switch failure.Class {
	case sharemount.MountClassMissingSudo:
		return "这台服务器还没保存 sudo 密码。先在服务器详情里设置 sudo 密码，再点「挂上」。", technical
	case sharemount.MountClassMissingSoftware:
		return "Linux 服务器还没安装 cifs-utils。请先安装：Debian/Ubuntu 用 sudo apt install cifs-utils，Fedora 用 sudo dnf install cifs-utils。", technical
	case sharemount.MountClassProtocolFailed:
		return "通常是用户名或密码不对，也可能是网络硬盘的 445 端口连不上。请核对账号密码，并确认服务器能访问这台网络硬盘。", technical
	case sharemount.MountClassNoDevice:
		return "这台服务器和网络硬盘没有共同网络。回到共享存储详情，检查登记的地址和网络。", technical
	case sharemount.MountClassSSHError:
		return "SSH 连接失败。先确认这台服务器仍然可以连接，再重试。", technical
	default:
		return "挂载失败。按页面提示处理后重试；需要排查时展开技术细节。", technical
	}
}

// recordLatestMount 把一次成功的单台挂载登记进最近现场状态表。成功挂载
// 本身就是远端已有 sshmgr 挂载配置并已挂载的登记，让之后移出可挂载范围
// 的服务器仍能出现在详情页的撤销授权区域。
func (s *shareRemoteTaskStore) recordLatestMount(shareID string, result *sharemanage.MountResult) {
	entry := webui.ShareCheckResult{
		ServerID: result.ServerID, ServerName: result.ServerName,
		Status: webui.ShareCheckStatusMounted, Managed: true,
		Version: result.Version, ObservedAt: time.Now().Format(time.RFC3339),
	}
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	s.recordLatestShareCheckLocked(shareID, entry)
}

func (s *shareRemoteTaskStore) recordLatestShareCheckLocked(
	shareID string, entry webui.ShareCheckResult,
) {
	results := s.latestChecks[shareID]
	for index := range results {
		if results[index].ServerID == entry.ServerID {
			results[index] = entry
			s.latestChecks[shareID] = results
			return
		}
	}
	s.latestChecks[shareID] = append(results, entry)
}
