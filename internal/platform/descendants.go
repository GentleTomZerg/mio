//go:build linux || darwin

package platform

import "sort"

func descendantsFrom(root int, children map[int][]int) []int {
	result := make([]int, 0)
	queue := append([]int(nil), children[root]...)
	sort.Ints(queue)
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		result = append(result, pid)
		next := append([]int(nil), children[pid]...)
		sort.Ints(next)
		queue = append(queue, next...)
	}
	return result
}
