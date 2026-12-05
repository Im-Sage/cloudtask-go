package main

import "fmt"

type Node struct {
	Name   string
	CPU    int
	Memory int
} // Node中保存剩余可分配资源

type Pod struct {
	Name   string
	CPU    int
	Memory int
}

func Filter(nodes []Node, pod Pod) []Node {
	candidates := make([]Node, 0, len(nodes))
	for i := 0; i < len(nodes); i++ {
		if nodes[i].CPU >= pod.CPU && nodes[i].Memory >= pod.Memory {
			candidates = append(candidates, nodes[i])
		}
	}
	return candidates
}

// 把这个Pod放进去之后，哪个节点还能留下更多的CPU给后续Pod
func Score(node Node, pod Pod) int {
	// 算出节点剩余CPU，即为分数
	return node.CPU - pod.CPU
}

func Schedule(nodes []Node, pod Pod) (Node, error) {
	// 1. 调用 Filter
	filterNode := Filter(nodes, pod)
	// 2. 如果没有可用 Node，返回 error
	if len(filterNode) == 0 {
		return Node{}, fmt.Errorf("没有可用的Node")
	}
	// 3. 对候选 Node 进行评分
	var suitNode = filterNode[0]
	maxScore := Score(filterNode[0], pod)
	for _, node := range filterNode {
		currentScore := Score(node, pod)
		if currentScore > maxScore {
			maxScore = currentScore
			suitNode = node
		}

	}
	// 4. 返回评分最高的 Node
	return suitNode, nil
}

func main() {
	nodes := []Node{
		{Name: "node-a", CPU: 1000, Memory: 1024},
		{Name: "node-b", CPU: 250, Memory: 2048},
		{Name: "node-c", CPU: 2000, Memory: 512},
	}

	pod := Pod{
		Name:   "cloudtask-api",
		CPU:    500,
		Memory: 256,
	}
	node, err := Schedule(nodes, pod)
	if err != nil {
		fmt.Printf("调度失败: %v\n", err)
		return
	}
	fmt.Printf("最佳节点为%s", node.Name)
}
