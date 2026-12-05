package main

import "fmt"

type Deployment struct {
	Name     string
	Replicas int // 期望状态
}

type Pod struct {
	Name  string // pod的名字
	Owner string // 标识Pod归属于哪个工作负载
}

type Controller struct {
	Pods   map[string]Pod // 集群
	NextID int            // 生成不同的pod名称
}

func (c *Controller) CountPods(owner string) int {
	// TODO:
	// 遍历 Pods
	// 统计属于指定工作负载owner的 Pod 数量
	count := 0
	for _, pod := range c.Pods {
		if pod.Owner == owner {
			count++
		}
	}
	return count
}

func (c *Controller) CreatePod(owner string) {
	if c.Pods == nil {
		c.Pods = make(map[string]Pod)
	}
	c.NextID++
	name := fmt.Sprintf("%s-pod-%d", owner, c.NextID)
	pod := Pod{
		Name:  name,
		Owner: owner,
	}
	c.Pods[name] = pod
}

func (c *Controller) DeletePod(owner string) {
	// TODO:
	// 找到属于指定工作负载的 Pod
	// 删除其中一个
	for name, pod := range c.Pods {
		if pod.Owner == owner {
			delete(c.Pods, name)
			return
		}
	}
}

func printState(step string, c *Controller, owner string) {
	fmt.Printf("=== %s (count=%d) ===\n", step, c.CountPods(owner))
	for name, pod := range c.Pods {
		fmt.Printf("  Pod: %s (owner=%s)\n", name, pod.Owner)
	}
}

func (c *Controller) Reconcile(d Deployment) error {
	// TODO:
	// 1. 校验 Replicas 不为负数
	if d.Replicas < 0 {
		return fmt.Errorf("Replicas 为负数")
	}
	// 2. 获取当前实际副本数
	actual := c.CountPods(d.Name)
	// 3. 副本不足则创建
	// if actual < d.Replicas {
	// 	c.CreatePod(d.Name)
	// }  if 条件语句只会判断一个
	for i := 0; i < d.Replicas-actual; i++ {
		c.CreatePod(d.Name)
	}
	// 4. 副本过多则删除
	// if actual > d.Replicas {
	// 	c.DeletePod(d.Name)
	// }
	for i := 0; i < actual-d.Replicas; i++ {
		c.DeletePod(d.Name)
	}
	// 5. 状态一致时不进行任何修改
	return nil
}

func main() {
	controller := &Controller{
		Pods: make(map[string]Pod),
	}

	deployment := Deployment{
		Name:     "cloudtask-api",
		Replicas: 3,
	}

	// 1. 首次调谐：从 0 扩容到 3
	if err := controller.Reconcile(deployment); err != nil {
		fmt.Printf("调谐失败: %v\n", err)
		return
	}
	printState("1. 初始扩容 (Replicas=3)", controller, deployment.Name)

	// 2. 再次调谐：状态一致时应幂等，不做任何修改
	if err := controller.Reconcile(deployment); err != nil {
		fmt.Printf("调谐失败: %v\n", err)
		return
	}
	printState("2. 幂等检查 (Replicas=3)", controller, deployment.Name)

	// 3. 模拟故障自愈：删掉 1 个 Pod 后重新调谐，应自动补齐新 Pod (pod-4)
	delete(controller.Pods, "cloudtask-api-pod-1")
	if err := controller.Reconcile(deployment); err != nil {
		fmt.Printf("调谐失败: %v\n", err)
		return
	}
	printState("3. 故障自愈后 (Replicas=3)", controller, deployment.Name)

	// 4. 缩容：将期望副本数改为 1
	deployment.Replicas = 1
	if err := controller.Reconcile(deployment); err != nil {
		fmt.Printf("调谐失败: %v\n", err)
		return
	}
	printState("4. 缩容后 (Replicas=1)", controller, deployment.Name)

	// 5. 异常校验：Replicas 为负数时返回错误
	deployment.Replicas = -1
	if err := controller.Reconcile(deployment); err != nil {
		fmt.Printf("=== 5. 非法副本校验 ===\n  预期报错: %v\n", err)
	}
}
