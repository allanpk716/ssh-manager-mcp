package mcpserver

// 票 #185：query_software_inventory 工具。权威面与单机用本地适配层按
// profile 查询 vault；客户端缓存面注入在线查询能力（设备码认证、固定传
// 输层安全的转发器），未注入时固定报错，绝不回退本地快照数据。

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"ssh-manager-mcp/internal/buildinfo"
	"ssh-manager-mcp/internal/softwareinventory"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
)

// QuerySoftwareInventoryInput 是 query_software_inventory 的输入。八个参
// 数全部可选；可见设备范围不在这里传，由查询执行方决定：本地查询按本
// 面 profile 计算，在线查询由权威端按设备码绑定的 profile 计算。
type QuerySoftwareInventoryInput struct {
	Format                string `json:"format,omitempty" jsonschema:"output format: json (structured device list; default), csv (flat inventory table text; the CSV is UTF-8 with a byte order mark and CRLF line endings), or cyclonedx (one CycloneDX 1.6 software bill of materials document per device, containing complete data including system packages, distribution-qualified package URLs, an operating-system main component, and container components with image digests; ready for vulnerability scanners such as Trivy or Grype)"`
	Device                string `json:"device,omitempty" jsonschema:"device name filter; omit for all visible devices"`
	Name                  string `json:"name,omitempty" jsonschema:"case-insensitive substring match on the software name; omit for all names"`
	ExactVersion          string `json:"exact_version,omitempty" jsonschema:"exact case-sensitive version string after trimming surrounding whitespace; omit for any version"`
	Site                  string `json:"site,omitempty" jsonschema:"site path filter including descendant sites; omit for all sites"`
	Network               string `json:"network,omitempty" jsonschema:"registered network name filter; the network may be physical or virtual; omit for all networks"`
	MinimumExposure       string `json:"minimum_exposure,omitempty" jsonschema:"minimum exposure level of any listening port; observed items use only local_machine | specific_address | all_addresses; local_area_network | virtual_local_area_network | public_network are accepted for compatibility but do not match observed items; omit for any"`
	Category              string `json:"category,omitempty" jsonschema:"category filter: operating_system | service_program | container | container_image | driver_firmware | system_package | unidentified_process; omit for any"`
	IncludeSystemPackages bool   `json:"include_system_packages,omitempty" jsonschema:"include system packages without listening ports; by default the result is the focus list, built on the rule of every program with a listening port: system packages without listening ports are omitted, while system packages with listening ports are returned by default as listening programs (name or exact_version implies true; set true for the full package list)"`
}

// SoftwareInventoryQuerier 是软件清单查询能力。权威面与单机注入本地适配
// 层；客户端缓存面注入 clientops 的在线转发器（实现方负责设备码认证与
// 权威端不可达时的固定错误文本）。
type SoftwareInventoryQuerier interface {
	QuerySoftwareInventory(in QuerySoftwareInventoryInput) (softwareinventory.QueryResult, error)
}

// QuerySoftwareInventoryOutput 是工具的输出形态。MaskedOutput 是全部工具
// 输出的统一遮蔽字段（见 masking.go 的测试约束）。
type QuerySoftwareInventoryOutput struct {
	MaskedOutput
	Devices   []softwareinventory.QueryDeviceResult `json:"devices" jsonschema:"matching devices, each with its software items, listening ports and exposure levels, source, collection time, and collection status; collection status includes pending_updates with security_count, items include package name, current version, available version, and whether it is from a security source, plus cache_updated_at, while pending_updates is absent when unknown; empty when format=csv"`
	CSV       string                                `json:"csv,omitempty" jsonschema:"flat inventory table text; one row per software item; only present for format=csv"`
	CycloneDX []CycloneDXDeviceBOM                  `json:"cyclonedx,omitempty" jsonschema:"one CycloneDX 1.6 software bill of materials document per device, including system packages; only present for format=cyclonedx"`
}

// CycloneDXDeviceBOM 是一台设备的完整 CycloneDX 文档文本。
type CycloneDXDeviceBOM struct {
	Device    string `json:"device"`
	CycloneDX string `json:"cyclonedx"`
}

// errSoftwareInventoryNotWired 是客户端面未注入在线查询能力时的固定错误
// 文本：明确指出不回退本地数据。
var errSoftwareInventoryNotWired = errors.New(
	"软件清单查询需要在线访问权威端，但这个客户端桥没有接上转发器；不会读取本地快照数据，请修复部署后重试")

// failClosedSoftwareInventoryQuerier 是客户端面的保底能力：只报错，不查询。
type failClosedSoftwareInventoryQuerier struct{}

func (failClosedSoftwareInventoryQuerier) QuerySoftwareInventory(
	QuerySoftwareInventoryInput,
) (softwareinventory.QueryResult, error) {
	return softwareinventory.QueryResult{}, errSoftwareInventoryNotWired
}

// localSoftwareInventoryQuerier 在权威端或单机的加密存储上按当前权限分组查询。
type localSoftwareInventoryQuerier struct {
	storeFn   func() *store.Store
	projectID string
}

func (q localSoftwareInventoryQuerier) QuerySoftwareInventory(
	in QuerySoftwareInventoryInput,
) (softwareinventory.QueryResult, error) {
	st := q.storeFn()
	profileID, err := sessionProfileID(st, q.projectID)
	if err != nil {
		return softwareinventory.QueryResult{}, err
	}
	granted, err := st.ServersForProfile(profileID)
	if err != nil {
		return softwareinventory.QueryResult{}, fmt.Errorf("读取当前权限分组的服务器授权失败: %w", err)
	}
	result, err := softwareinventory.New(st).Query(softwareinventory.QueryOptions{
		Device:                in.Device,
		Name:                  in.Name,
		ExactVersion:          in.ExactVersion,
		Site:                  in.Site,
		Network:               in.Network,
		MinimumExposure:       softwareinventory.Exposure(in.MinimumExposure),
		Category:              softwareinventory.Category(in.Category),
		IncludeSystemPackages: in.IncludeSystemPackages,
		Visibility:            softwareinventory.DevicesVisibleThroughServers(granted...),
	})
	if err != nil {
		return softwareinventory.QueryResult{}, err
	}
	if profile, profileErr := st.GetProfile(profileID); profileErr == nil && profile != nil && profile.Name != "" {
		result.ProfileName = profile.Name
	} else {
		result.ProfileName = profileID
	}
	return result, nil
}

// registerSoftwareInventoryTool 注册 query_software_inventory。inventory 为
// nil 时使用本地适配层（权威端与单机）；客户端面由 newCacheBroker 注入在
// 线转发器或保底报错能力。
func registerSoftwareInventoryTool(
	srv *mcp.Server,
	busy *BusyTracker,
	storeFn func() *store.Store,
	hkFn func() sshbroker.HostKeyStore,
	projectID string,
	inventory SoftwareInventoryQuerier,
) {
	if inventory == nil {
		inventory = localSoftwareInventoryQuerier{storeFn: storeFn, projectID: projectID}
	}
	addTrackedTool(srv, busy, storeFn, hkFn,
		&mcp.Tool{
			Name:        BrokerTools[17], // "query_software_inventory"（票 #185）
			Description: "Query the observed software inventory (devices' installed software with precise versions, listening ports with exposure levels, source, collection time, and each device's collection status including whether its inventory is stale; collection status includes pending_updates with security_count, items include package name, current version, available version, and whether it is from a security source, plus cache_updated_at, while pending_updates is absent when unknown). All eight filters are optional: device (name), name (case-insensitive substring), exact_version (verbatim equality), site (including descendant sites), network (registered physical or virtual network name), minimum_exposure (observed listening ports use only local_machine, specific_address, and all_addresses; local_area_network, virtual_local_area_network, and public_network remain accepted for compatibility but do not match observed items), category, include_system_packages (default false — the result is the focus list of items with an attack surface, built on the rule of every program with a listening port: system packages without listening ports are omitted, packages with listening ports appear as listening programs and are therefore returned by default, and name or exact_version implies true; set true to return the full package list). format optionally returns the same filtered result as flat CSV table text (one row per software item, UTF-8 with byte order mark, CRLF line endings), or format=cyclonedx returns one CycloneDX 1.6 software bill of materials document per device with complete data (including system packages, distribution-qualified package URLs, an operating-system main component, and container components with image digests) that can be given directly to Trivy, Grype, and other vulnerability scanners. Visibility follows YOUR profile: only managed devices with at least one server entry you may use; unmanaged devices never appear. On a cache client this tool queries the authority online — if the authority is unreachable it fails with a fixed error and never falls back to local data.",
		},
		func(_ context.Context, _ *mcp.CallToolRequest, in QuerySoftwareInventoryInput) (*mcp.CallToolResult, QuerySoftwareInventoryOutput, error) {
			if format := in.Format; format != "" && format != "json" && format != "csv" && format != "cyclonedx" {
				return &mcp.CallToolResult{
						IsError: true,
						Content: []mcp.Content{&mcp.TextContent{
							Text: "format 参数只支持 json、csv 或 cyclonedx",
						}},
					}, QuerySoftwareInventoryOutput{
						Devices: []softwareinventory.QueryDeviceResult{},
					}, nil
			}
			query := in
			if in.Format == "cyclonedx" {
				query.IncludeSystemPackages = true
			}
			result, err := inventory.QuerySoftwareInventory(query)
			if err != nil {
				// 空数组而不是 nil：工具输出的 JSON 结构里 devices 恒为数组。
				return &mcp.CallToolResult{
					IsError: true,
					Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
				}, QuerySoftwareInventoryOutput{Devices: []softwareinventory.QueryDeviceResult{}}, nil
			}
			if in.Format == "csv" {
				blob, err := softwareinventory.MarshalCSV(result)
				if err != nil {
					return &mcp.CallToolResult{
							IsError: true,
							Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
						}, QuerySoftwareInventoryOutput{
							Devices: []softwareinventory.QueryDeviceResult{},
						}, nil
				}
				return nil, QuerySoftwareInventoryOutput{
					Devices: []softwareinventory.QueryDeviceResult{}, CSV: string(blob),
				}, nil
			}
			if in.Format == "cyclonedx" {
				documents, err := softwareinventory.MarshalCycloneDXPerDevice(result, softwareinventory.CycloneDXExportOptions{
					GeneratedAt:       time.Now().UTC(),
					SSHManagerVersion: buildinfo.Version,
					ProfileName:       result.ProfileName,
				})
				if err != nil {
					return &mcp.CallToolResult{
							IsError: true,
							Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
						}, QuerySoftwareInventoryOutput{
							Devices: []softwareinventory.QueryDeviceResult{},
						}, nil
				}
				documentsByDevice := make([]CycloneDXDeviceBOM, 0, len(documents))
				for _, document := range documents {
					documentsByDevice = append(documentsByDevice, CycloneDXDeviceBOM{
						Device: document.DeviceName, CycloneDX: string(document.Document),
					})
				}
				return nil, QuerySoftwareInventoryOutput{
					Devices:   []softwareinventory.QueryDeviceResult{},
					CycloneDX: documentsByDevice,
				}, nil
			}
			return nil, QuerySoftwareInventoryOutput{Devices: result.Devices}, nil
		},
	)
}
