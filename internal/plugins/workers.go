package plugins

import "sync"

// Join bounded workers before releasing their invocation state or buffers.
func runWorkers(count, parallelism int, operation func(int)) {
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(count, parallelism) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				operation(index)
			}
		}()
	}
	for index := 0; index < count; index++ {
		jobs <- index
	}
	close(jobs)
	workers.Wait()
}
