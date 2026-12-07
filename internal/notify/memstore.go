package notify

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"
)

// MemStore keeps everything in memory. Tests use it, and the server falls back to nothing
// else: production always uses PGStore.
type MemStore struct {
	mu       sync.Mutex
	settings Settings
	channels []Channel
	devices  []Device
	sent     map[string]bool
	state    map[string]string
	nextID   int32
}

func NewMemStore() *MemStore {
	return &MemStore{settings: Settings{Language: "en"}, sent: map[string]bool{}, state: map[string]string{}}
}

func (m *MemStore) Settings(context.Context) (Settings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneSettings(m.settings), nil
}

func (m *MemStore) SaveSettings(_ context.Context, s Settings) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.settings = cloneSettings(s)
	return nil
}

// cloneSettings copies the per-car map, so a caller changing what it read changes nothing here
// until it saves, as with PGStore.
func cloneSettings(s Settings) Settings {
	if s.Cars != nil {
		cars := make(map[int32]CarSettings, len(s.Cars))
		for id, c := range s.Cars {
			cars[id] = CarSettings{Disabled: slices.Clone(c.Disabled), Switched: slices.Clone(c.Switched), Params: maps.Clone(c.Params)}
		}
		s.Cars = cars
	}
	return s
}

func (m *MemStore) Channels(context.Context) ([]Channel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.channels), nil
}

func (m *MemStore) Channel(_ context.Context, id int32) (Channel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.channels {
		if c.ID == id {
			return c, nil
		}
	}
	return Channel{}, ErrNotFound
}

func (m *MemStore) CreateChannel(_ context.Context, c Channel) (Channel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	c.ID = m.nextID
	m.channels = append(m.channels, c)
	return c, nil
}

func (m *MemStore) UpdateChannel(_ context.Context, c Channel) (Channel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.channels {
		if m.channels[i].ID == c.ID {
			c.LastSuccessAt, c.LastError, c.LastErrorAt = m.channels[i].LastSuccessAt, m.channels[i].LastError, m.channels[i].LastErrorAt
			m.channels[i] = c
			return c, nil
		}
	}
	return Channel{}, ErrNotFound
}

func (m *MemStore) DeleteChannel(_ context.Context, id int32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.channels)
	m.channels = slices.DeleteFunc(m.channels, func(c Channel) bool { return c.ID == id })
	if len(m.channels) == n {
		return ErrNotFound
	}
	return nil
}

func (m *MemStore) ChannelResult(_ context.Context, id int32, err error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for i := range m.channels {
		if m.channels[i].ID != id {
			continue
		}
		if err == nil {
			m.channels[i].LastSuccessAt, m.channels[i].LastError, m.channels[i].LastErrorAt = &now, nil, nil
		} else {
			msg := err.Error()
			m.channels[i].LastError, m.channels[i].LastErrorAt = &msg, &now
		}
	}
	return nil
}

func (m *MemStore) Devices(context.Context) ([]Device, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.devices), nil
}

func (m *MemStore) SaveDevice(_ context.Context, d Device) (Device, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d.CreatedAt = time.Now()
	for i := range m.devices {
		if m.devices[i].Handle == d.Handle {
			d.CreatedAt = m.devices[i].CreatedAt
			m.devices[i] = d
			return d, nil
		}
	}
	m.devices = append(m.devices, d)
	return d, nil
}

func (m *MemStore) DeleteDevice(_ context.Context, handle string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.devices)
	m.devices = slices.DeleteFunc(m.devices, func(d Device) bool { return d.Handle == handle })
	if len(m.devices) == n {
		return ErrNotFound
	}
	return nil
}

func (m *MemStore) DeviceResult(_ context.Context, handle, status string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for i := range m.devices {
		if m.devices[i].Handle == handle {
			s := status
			m.devices[i].LastStatus, m.devices[i].LastSentAt = &s, &now
		}
	}
	return nil
}

func (m *MemStore) MarkSent(_ context.Context, key string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sent[key] {
		return false, nil
	}
	m.sent[key] = true
	return true, nil
}

func (m *MemStore) State(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state[key], nil
}

func (m *MemStore) SetState(_ context.Context, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state[key] = value
	return nil
}
