package canvasapi

import (
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/pluginpolicy"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pluginrunner"
)

// canvasWorkerEnabled 是全局总开关（缺省开启：部署了 worker 就应当可用）。
//
// 为什么单独一个开关：发布/排障时需要「保留代码、立刻退回 503」，而不是回滚镜像。
// 关闭后所有执行面能力都为 false，但媒体生成（在 Go 内）不受影响。
func canvasWorkerEnabled() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("LD_CANVAS_WORKER_ENABLED")))
	return raw != "0" && raw != "false" && raw != "off"
}

// workerOnlineWindow 与 worker 心跳间隔绑定：30s 没心跳即视为离线。
const workerOnlineWindow = 30 * time.Second

// canvasWorkspaceProtocolVersion 是工作区协议版本：桌面只接受 >=2（服务端权威 HTTP 工作区）。
const canvasWorkspaceProtocolVersion = 2

type hostCapabilitiesResp struct {
	Host    string `json:"host"`
	Plugins struct {
		Market        bool     `json:"market"`
		Install       bool     `json:"install"`
		InstallKinds  []string `json:"installKinds"`
		ToolExecution bool     `json:"toolExecution"`
		ToolRunner    bool     `json:"toolRunner"`
	} `json:"plugins"`
	LocalModels  bool `json:"localModels"`
	CanvasWorker bool `json:"canvasWorker"`
	// CanvasWorkspace 是桌面端工作区协议版本。桌面据此决定能否打开云端项目：
	// 2 = 服务端权威 HTTP 工作区（无本地镜像）；旧客户端看到 <2 必须拒绝打开而不是静默降级。
	CanvasWorkspace int `json:"canvasWorkspace"`
	// Capabilities 是**按能力**的可用性：前端据此禁用入口并给出原因。
	// 与 CanvasWorker 的差别：媒体在 Go 内执行，不需要执行节点（agent 才需要）。
	Capabilities struct {
		Media  bool `json:"media"`
		Ffmpeg bool `json:"ffmpeg"`
		Agent  bool `json:"agent"`
		Previz bool `json:"previz"`
		Kiln   bool `json:"kiln"`
	} `json:"capabilities"`
	Workers struct {
		Active  int    `json:"active"`
		Version string `json:"version"`
	} `json:"workers"`
	// CapabilityReasons 是「为什么不可用」的**枚举**（中文文案只在客户端一处翻译）。
	//
	// 只在该能力为 false 时出现对应键；全部可用时是空对象。
	// 取值：worker_disabled（全局开关关闭）/ no_online_worker（无在线节点）/
	// cap_not_reported（在线节点未上报该能力）。
	CapabilityReasons map[string]string `json:"capabilityReasons"`
}

// 能力不可用的原因枚举（与客户端 `describeCapability` 的翻译表逐字对应）。
const (
	capabilityReasonWorkerDisabled = "worker_disabled"
	capabilityReasonNoOnlineWorker = "no_online_worker"
	capabilityReasonCapNotReported = "cap_not_reported"
	// capabilityReasonModelNotInstalled 是本地模型独有的原因：节点在线且上报了能力，
	// 但平台没有安装任何启用中的权重（要管理员去装，不是等一会儿就好）。
	capabilityReasonModelNotInstalled = "model_not_installed"
)

// localModelWorkerCapability 是执行节点上报的能力名（与 worker 的 KINDS/CAPS 成对）。
const localModelWorkerCapability = "localModels"

// localModelsInstalled 统计应用下已安装且启用中的权重数。
func localModelsInstalled(appID uint64) int {
	if db.DB == nil || appID == 0 {
		return 0
	}
	var n int64
	if err := db.DB.Model(&model.CanvasLocalModel{}).
		Where("app_id = ? AND enabled = ?", appID, true).Count(&n).Error; err != nil {
		return 0
	}
	return int(n)
}

// localModelReason 是本地模型可执行性的**唯一判据**（host-capabilities 与作业提交共用）。
//
// 三个条件缺一不可：全局开关 ∧ 在线执行节点上报能力 ∧ 平台已安装启用中的权重。
// 返回空串表示可用，否则是 capabilityReasons 的枚举值。
func localModelReason(probe workerCapabilities, appID uint64) string {
	if reason := probe.reason(localModelWorkerCapability); reason != "" {
		return reason
	}
	if localModelsInstalled(appID) == 0 {
		return capabilityReasonModelNotInstalled
	}
	return ""
}

// workerCapabilities 是一次「执行面能力」探测的快照：全局开关 + 30s 内在线节点及其上报能力。
type workerCapabilities struct {
	enabled bool
	active  int
	version string
	caps    map[string]bool
}

// probeWorkerCapabilities 读一次在线节点表，派生全部能力位（一次查询，不按能力各查一遍）。
func probeWorkerCapabilities() workerCapabilities {
	caps, active, version := onlineWorkerCaps()
	return workerCapabilities{enabled: canvasWorkerEnabled(), active: active, version: version, caps: caps}
}

// online 是能力可用性的**唯一谓词**：全局开关 ∧ 有在线节点 ∧ 节点上报该能力。
//
// `getHostCapabilities` 与 `workerCapabilityOnline` 都只经它判定，不各写一份。
func (p workerCapabilities) online(capability string) bool {
	return p.enabled && p.active > 0 && p.caps[capability]
}

// reason 给出不可用原因（可用时返回空串）。
func (p workerCapabilities) reason(capability string) string {
	switch {
	case !p.enabled:
		return capabilityReasonWorkerDisabled
	case p.active == 0:
		return capabilityReasonNoOnlineWorker
	case !p.caps[capability]:
		return capabilityReasonCapNotReported
	default:
		return ""
	}
}

// getHostCapabilities GET /api/canvas/host-capabilities —— UI 与服务端门禁的唯一能力口径。
//
// 能力由「全局开关 ∧ 在线执行节点」派生，不设第二套按能力配置：
// 节点上报什么 caps，就开放什么能力；没有在线节点时一律 503（与今天一致）。
// `capabilityReasons` 与布尔同源，只补「为什么不可用」的枚举，不改布尔语义。
func getHostCapabilities(c *gin.Context) {
	kinds := pluginpolicy.WebInstallKinds()
	out := hostCapabilitiesResp{Host: "server-web", CanvasWorkspace: canvasWorkspaceProtocolVersion}
	out.Plugins.Market = true
	out.Plugins.Install = len(kinds) > 0
	out.Plugins.InstallKinds = kinds
	// 工具插件执行 = 在线 agent ∧ runner 健康：助手是唯一执行方，
	// 没有 agent 时即使 runner 活着也没有调用入口。
	out.Plugins.ToolExecution = false
	out.Plugins.ToolRunner = pluginrunner.HealthyCached()

	probe := probeWorkerCapabilities()
	out.CanvasWorker = probe.enabled && probe.active > 0
	out.Workers.Active = probe.active
	out.Workers.Version = probe.version

	// 媒体生成在 Go 内执行（进程内走平台媒体入口），不依赖执行节点；
	// 只有 ffmpeg/助手/白模/Kiln 需要 worker。用同一个开关把媒体也关掉，
	// 会出现「明明能生成却提示服务不可用」的假故障。
	out.Capabilities.Media = true
	out.Capabilities.Ffmpeg = probe.online("ffmpeg")
	out.Capabilities.Agent = probe.online("agent")
	out.Capabilities.Previz = probe.online("previz")
	out.Capabilities.Kiln = probe.online("kiln")
	// 诊断字段与布尔同源：同一个谓词同时给出「能不能」与「为什么不能」。
	out.CapabilityReasons = map[string]string{}
	for _, capability := range []string{"ffmpeg", "agent", "previz", "kiln"} {
		if reason := probe.reason(capability); reason != "" {
			out.CapabilityReasons[capability] = reason
		}
	}
	// 本地模型由服务端执行节点承担：与用户面提交门禁共用 localModelReason，不各写一份。
	if reason := localModelReason(probe, defaultAppID()); reason != "" {
		out.CapabilityReasons["localModels"] = reason
	} else {
		out.LocalModels = true
	}
	// 工具插件的执行入口只在助手运行时里存在：runner 基质 ∧ agent 在线。
	// runner 判据只在 pluginrunner 里实现一份（插件目录的 executable 也复用它）。
	out.Plugins.ToolExecution = out.Capabilities.Agent && pluginrunner.ToolExecutionAvailable()
	response.OK(c, out)
}

// onlineWorkerCaps 汇总 30s 内有心跳的执行节点：能力取并集，版本取最新心跳的实例。
func onlineWorkerCaps() (map[string]bool, int, string) {
	caps := map[string]bool{}
	if db.DB == nil {
		return caps, 0, ""
	}
	var rows []model.CanvasWorkerInstance
	if err := db.DB.Where("last_seen > ?", time.Now().Add(-workerOnlineWindow)).
		Order("last_seen DESC").Find(&rows).Error; err != nil {
		return caps, 0, ""
	}
	version := ""
	for i := range rows {
		if i == 0 {
			version = rows[i].Version
		}
		var list []string
		if len(rows[i].Caps) > 0 {
			_ = json.Unmarshal(rows[i].Caps, &list)
		}
		for _, item := range list {
			caps[strings.TrimSpace(item)] = true
		}
	}
	return caps, len(rows), version
}
