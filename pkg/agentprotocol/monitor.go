package agentprotocol

// HostMetrics 是可选心跳扩展。无法采集的容量、设备和速率省略，不以 0 代替。
type HostMetrics struct {
	UptimeSeconds    uint64             `json:"uptimeSeconds,omitempty"`
	Processes        int                `json:"processes,omitempty"`
	LoadAverage      []float64          `json:"loadAverage,omitempty"`
	Volumes          []Volume           `json:"volumes,omitempty"`
	Interfaces       []NetworkInterface `json:"interfaces,omitempty"`
	Network          *Throughput        `json:"network,omitempty"`
	DiskIO           *Throughput        `json:"diskIO,omitempty"`
	SwapTotal        uint64             `json:"swapTotal,omitempty"`
	SwapFree         *uint64            `json:"swapFree,omitempty"`
	BlockedProcesses *uint64            `json:"blockedProcesses,omitempty"`
	OOMKills         *uint64            `json:"oomKills,omitempty"`
	Pressure         *HostPressure      `json:"pressure,omitempty"`
}

// HostPressure 是 Linux PSI some avg10，表示最近 10 秒内至少有一个任务等待资源的时间百分比。
type HostPressure struct {
	CPU    *float64 `json:"cpu,omitempty"`
	Memory *float64 `json:"memory,omitempty"`
	IO     *float64 `json:"io,omitempty"`
}

// Throughput 是相邻采样之间的字节速率，分别对应接收和发送，或读取和写入。
type Throughput struct {
	In  float64 `json:"in"`
	Out float64 `json:"out"`
}

type Volume struct {
	Mount     string  `json:"mount"`
	Total     uint64  `json:"total"`
	Available uint64  `json:"available"`
	Files     uint64  `json:"files,omitempty"`
	FilesFree *uint64 `json:"filesFree,omitempty"`
}

type NetworkInterface struct {
	Name     string `json:"name"`
	Received uint64 `json:"received"`
	Sent     uint64 `json:"sent"`
	Errors   uint64 `json:"errors"`
	Drops    uint64 `json:"drops"`
}
