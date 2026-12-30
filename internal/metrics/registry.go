package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

func NewRegistry() *prometheus.Registry {
	// TODO 1：创建独立的 Registry
	reg := prometheus.NewRegistry()

	// TODO 2：注册 Go Collector（采集 goroutine、GC、内存分配等 Go 运行时指标）
	reg.MustRegister(collectors.NewGoCollector())

	// TODO 3：注册 Process Collector（采集进程级 CPU、内存、文件描述符等指标）
	reg.MustRegister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	return reg
}
