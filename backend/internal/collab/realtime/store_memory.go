package realtime

import (
	"sort"
	"sync"
	"time"
)

// MemoryRoomStore 是 RoomStore 的内存实现（仅用于测试/单机本地引擎协议验证）。
type MemoryRoomStore struct {
	mu        sync.Mutex
	snapshots map[string]struct {
		seq   int64
		state []byte
	}
	updates map[string][]RoomUpdate
	rooms   map[string]*memRoom
}

type memRoom struct {
	owner       string
	epoch       int64
	lastSeq     int64
	snapshotVer int64
	leaseUntil  time.Time
}

func NewMemoryRoomStore() *MemoryRoomStore {
	return &MemoryRoomStore{
		snapshots: make(map[string]struct {
			seq   int64
			state []byte
		}),
		updates: make(map[string][]RoomUpdate),
		rooms:   make(map[string]*memRoom),
	}
}

func (s *MemoryRoomStore) Load(projectID string) ([]byte, int64, []RoomUpdate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var snapData []byte
	var snapSeq int64
	if snap, ok := s.snapshots[projectID]; ok {
		snapData = append([]byte(nil), snap.state...)
		snapSeq = snap.seq
	}
	var out []RoomUpdate
	for _, u := range s.updates[projectID] {
		if u.Seq > snapSeq {
			out = append(out, RoomUpdate{Seq: u.Seq, Update: append([]byte(nil), u.Update...)})
		}
	}
	return snapData, snapSeq, out, nil
}

func (s *MemoryRoomStore) Claim(projectID, instanceID string, lease time.Duration) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if lease <= 0 {
		lease = 5 * time.Minute
	}
	now := time.Now()
	room := s.rooms[projectID]
	if room == nil {
		room = &memRoom{owner: instanceID, epoch: 1, leaseUntil: now.Add(lease)}
		s.rooms[projectID] = room
		// 恢复已有 update 的最大 seq。
		for _, u := range s.updates[projectID] {
			if u.Seq > room.lastSeq {
				room.lastSeq = u.Seq
			}
		}
		return room.epoch, nil
	}
	if room.owner == instanceID {
		room.leaseUntil = now.Add(lease)
		return room.epoch, nil
	}
	if room.owner != "" && room.leaseUntil.After(now) {
		return 0, ErrRoomBusy
	}
	room.owner = instanceID
	room.epoch++
	room.leaseUntil = now.Add(lease)
	return room.epoch, nil
}

// ExpireLease 把指定房间的租约置为已过期（仅测试用于模拟实例崩溃/租约超时）。
func (s *MemoryRoomStore) ExpireLease(projectID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if room := s.rooms[projectID]; room != nil {
		room.leaseUntil = time.Now().Add(-time.Second)
	}
}

func (s *MemoryRoomStore) AppendUpdate(projectID, instanceID string, epoch int64, _ uint64, update []byte, _ time.Duration) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	room := s.rooms[projectID]
	if room == nil {
		return 0, ErrRoomNotFound
	}
	if room.owner != instanceID || room.epoch != epoch {
		return 0, ErrFenced
	}
	room.lastSeq++
	seq := room.lastSeq
	s.updates[projectID] = append(s.updates[projectID], RoomUpdate{Seq: seq, Update: append([]byte(nil), update...)})
	return seq, nil
}

func (s *MemoryRoomStore) SaveSnapshot(projectID, instanceID string, epoch int64, state []byte, lastSeq int64, keepWindow int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	room := s.rooms[projectID]
	if room == nil {
		return 0, ErrRoomNotFound
	}
	if room.owner != instanceID || room.epoch != epoch {
		return 0, ErrFenced
	}
	room.snapshotVer++
	s.snapshots[projectID] = struct {
		seq   int64
		state []byte
	}{seq: lastSeq, state: append([]byte(nil), state...)}
	cutoff := lastSeq - keepWindow
	if cutoff > 0 {
		list := s.updates[projectID]
		sort.Slice(list, func(i, j int) bool { return list[i].Seq < list[j].Seq })
		kept := list[:0]
		for _, u := range list {
			if u.Seq > cutoff {
				kept = append(kept, u)
			}
		}
		s.updates[projectID] = kept
	}
	return room.snapshotVer, nil
}
