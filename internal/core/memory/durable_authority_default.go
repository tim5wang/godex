//go:build !gmem_probe

package memory

import "errors"

func openDurableAuthority(string, durableMarker) (durableAuthority, error) {
	return nil, errors.New("memory: the active durable cutover requires a gmem-enabled GoDex")
}

func (m *Manager) provisionDurableWrite() error { return nil }
