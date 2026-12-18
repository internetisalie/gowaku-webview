//go:build linux

package ipc

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
)

var shmSeq atomic.Uint64

type shmRegion struct {
	name string
	path string
	file *os.File
	data []byte
}

// createSHM creates a POSIX shared memory backing file in /dev/shm with pure Go (CGO_ENABLED=0).
func createSHM(size uint32) (*shmRegion, error) {
	if size == 0 {
		return nil, nil
	}
	id := shmSeq.Add(1)
	name := fmt.Sprintf("/gwv-%d-%d", os.Getpid(), id)
	path := filepath.Join("/dev/shm", name[1:])
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, fmt.Errorf("create shm %s: %w", path, err)
	}
	if err := f.Truncate(int64(size)); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("truncate shm %s: %w", path, err)
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, int(size), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("mmap shm %s: %w", path, err)
	}
	return &shmRegion{name: name, path: path, file: f, data: data}, nil
}

func (r *shmRegion) Close() {
	if r == nil {
		return
	}
	if r.data != nil {
		_ = syscall.Munmap(r.data)
		r.data = nil
	}
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
	if r.path != "" {
		_ = os.Remove(r.path)
		r.path = ""
	}
}
