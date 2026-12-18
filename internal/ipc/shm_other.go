//go:build !linux

package ipc

type shmRegion struct {
	name string
	data []byte
}

func createSHM(size uint32) (*shmRegion, error) {
	return nil, nil
}

func (r *shmRegion) Close() {}
