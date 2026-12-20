package canvas

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"yingce/backend/internal/kernel"
)

type PresencePoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type PresenceNode struct {
	ID string `json:"id"`
	PresencePoint
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type CanvasPresence struct {
	ID        string         `json:"id"`
	Number    int            `json:"number"`
	Cursor    *PresencePoint `json:"cursor"`
	Drag      []PresenceNode `json:"drag"`
	UpdatedAt int64          `json:"updatedAt"`
}

type RealtimeEvent struct {
	Type   string          `json:"type"`
	Peer   *CanvasPresence `json:"peer,omitempty"`
	PeerID string          `json:"peerId,omitempty"`
}

type realtimeEnvelope struct {
	RealtimeEvent
	Source       string           `json:"source"`
	TargetPeerID string           `json:"targetPeerId,omitempty"`
	Peers        []CanvasPresence `json:"peers,omitempty"`
}

type roomSubscription struct {
	ctx    context.Context
	cancel context.CancelFunc
	pubsub *redis.PubSub
}

const (
	maxRealtimeSessionsPerUser = 128
	maxHelloReplyWorkers       = 16
)

// Presence is ephemeral; cursor and drag messages never enter the database.
type RealtimeHub struct {
	mu           sync.RWMutex
	closed       bool
	ctx          context.Context
	cancel       context.CancelFunc
	wg           sync.WaitGroup
	closeOnce    sync.Once
	rooms        map[string]map[string]*RealtimeSession
	roomSubs     map[string]*roomSubscription
	perUserCount map[string]int
	helloSlots   chan struct{}
	redis        *redis.Client
	id           string
}

type RealtimeSession struct {
	hub    *RealtimeHub
	userID string
	room   string
	peer   CanvasPresence
	mu     sync.Mutex
	closed bool
	Events chan RealtimeEvent
	ctx    context.Context
	cancel context.CancelFunc
	once   sync.Once
}

func NewRealtimeHub(client *redis.Client) *RealtimeHub {
	ctx, cancel := context.WithCancel(context.Background())
	return &RealtimeHub{
		ctx:          ctx,
		cancel:       cancel,
		rooms:        make(map[string]map[string]*RealtimeSession),
		roomSubs:     make(map[string]*roomSubscription),
		perUserCount: make(map[string]int),
		helloSlots:   make(chan struct{}, maxHelloReplyWorkers),
		redis:        client,
		id:           kernel.NewID(),
	}
}

func (h *RealtimeHub) hubContext() context.Context {
	if h != nil && h.ctx != nil {
		return h.ctx
	}
	return context.Background()
}

func (h *RealtimeHub) isClosed() bool {
	if h == nil {
		return true
	}
	h.mu.RLock()
	closed := h.closed
	h.mu.RUnlock()
	return closed
}

// Close cancels all active realtime sessions, tears down Redis room subscriptions,
// and waits for room receiver goroutines to exit cleanly before DB/Redis shutdown.
func (h *RealtimeHub) Close() {
	if h == nil {
		return
	}
	h.closeOnce.Do(func() {
		h.mu.Lock()
		h.closed = true
		if h.cancel != nil {
			h.cancel()
		}
		var sessions []*RealtimeSession
		for _, members := range h.rooms {
			for _, session := range members {
				sessions = append(sessions, session)
			}
		}
		subs := make([]*roomSubscription, 0, len(h.roomSubs))
		for room, sub := range h.roomSubs {
			subs = append(subs, sub)
			delete(h.roomSubs, room)
		}
		h.mu.Unlock()
		for _, session := range sessions {
			session.cancel()
		}
		for _, sub := range subs {
			sub.cancel()
			_ = sub.pubsub.Close()
		}
		h.wg.Wait()
	})
}

func realtimeRoom(userID, canvasID string) string {
	return "canvas:realtime:v1:" + base64.RawURLEncoding.EncodeToString([]byte(userID)) + ":" + base64.RawURLEncoding.EncodeToString([]byte(canvasID))
}

func (h *RealtimeHub) Open(ctx context.Context, userID, canvasID string) (*RealtimeSession, []CanvasPresence, error) {
	if h.isClosed() {
		return nil, nil, errors.New("画布实时服务正在关闭")
	}
	ctx, cancel := context.WithCancel(ctx)
	s := &RealtimeSession{hub: h, userID: userID, room: realtimeRoom(userID, canvasID), peer: CanvasPresence{ID: kernel.NewID(), UpdatedAt: time.Now().UnixMilli()}, Events: make(chan RealtimeEvent, 128), ctx: ctx, cancel: cancel}
	if h.redis != nil {
		if err := s.claimDeviceNumber(); err != nil {
			cancel()
			return nil, nil, err
		}
	}
	var createdSub *roomSubscription
	var discardSub *roomSubscription
	var peers []CanvasPresence
	startRoomReceiver := false
	for {
		h.mu.Lock()
		if h.closed {
			h.mu.Unlock()
			if createdSub != nil {
				createdSub.cancel()
				_ = createdSub.pubsub.Close()
			}
			cancel()
			if h.redis != nil {
				s.releaseDeviceNumber()
			}
			return nil, nil, errors.New("画布实时服务正在关闭")
		}
		if len(h.rooms[s.room]) >= 64 || (userID != "" && h.perUserCount[userID] >= maxRealtimeSessionsPerUser) {
			h.mu.Unlock()
			if createdSub != nil {
				createdSub.cancel()
				_ = createdSub.pubsub.Close()
			}
			cancel()
			if h.redis != nil {
				s.releaseDeviceNumber()
			}
			return nil, nil, errors.New("此画布打开的窗口过多")
		}
		if h.redis != nil && h.roomSubs[s.room] == nil && createdSub == nil {
			h.mu.Unlock()
			subCtx, subCancel := context.WithCancel(h.hubContext())
			pubsub := h.redis.Subscribe(subCtx, s.room)
			ready, stop := context.WithTimeout(ctx, 3*time.Second)
			_, err := pubsub.Receive(ready)
			stop()
			if err != nil {
				subCancel()
				_ = pubsub.Close()
				cancel()
				s.releaseDeviceNumber()
				return nil, nil, err
			}
			createdSub = &roomSubscription{ctx: subCtx, cancel: subCancel, pubsub: pubsub}
			continue
		}
		if createdSub != nil {
			if h.roomSubs[s.room] == nil {
				h.roomSubs[s.room] = createdSub
				startRoomReceiver = true
			} else {
				// 延迟到释放全局锁后再关闭冗余 Redis PubSub，避免网络 IO 阻塞全站房间操作。
				discardSub = createdSub
				createdSub = nil
			}
		}
		if h.rooms[s.room] == nil {
			h.rooms[s.room] = make(map[string]*RealtimeSession)
		}
		peers = make([]CanvasPresence, 0, len(h.rooms[s.room])+1)
		used := make(map[int]bool)
		for _, existing := range h.rooms[s.room] {
			peer := existing.Snapshot()
			peers = append(peers, peer)
			used[peer.Number] = true
		}
		if h.redis == nil {
			s.peer.Number = 1
			for used[s.peer.Number] {
				s.peer.Number++
			}
		}
		h.rooms[s.room][s.peer.ID] = s
		if userID != "" {
			if h.perUserCount == nil {
				h.perUserCount = make(map[string]int)
			}
			h.perUserCount[userID]++
		}
		peers = append(peers, s.Snapshot())
		if startRoomReceiver {
			h.wg.Add(1)
		}
		h.mu.Unlock()
		break
	}
	if discardSub != nil {
		discardSub.cancel()
		_ = discardSub.pubsub.Close()
	}
	if startRoomReceiver {
		go h.receiveRoom(s.room, createdSub)
	}
	peer := s.Snapshot()
	h.publish(s.room, RealtimeEvent{Type: "peer", Peer: &peer})
	// Other instances answer with their participants, including idle cursors.
	h.publish(s.room, RealtimeEvent{Type: "hello", PeerID: peer.ID})
	return s, peers, nil
}

func (h *RealtimeHub) Changed(userID, canvasID string) {
	h.publish(realtimeRoom(userID, canvasID), RealtimeEvent{Type: "invalidate"})
}

func (h *RealtimeHub) deliver(room string, event RealtimeEvent) {
	h.deliverEnvelope(room, realtimeEnvelope{RealtimeEvent: event})
}

func (h *RealtimeHub) deliverEnvelope(room string, env realtimeEnvelope) {
	if env.Type == "hello" {
		return
	}
	sendToSession := func(session *RealtimeSession, event RealtimeEvent) {
		select {
		case session.Events <- event:
		default:
			session.cancel() // Slow consumers reconnect and read a fresh snapshot.
		}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if env.TargetPeerID != "" {
		session := h.rooms[room][env.TargetPeerID]
		if session == nil {
			return
		}
		if env.Type == "peers_snapshot" {
			for i := range env.Peers {
				peer := env.Peers[i]
				sendToSession(session, RealtimeEvent{Type: "peer", Peer: &peer})
			}
			return
		}
		sendToSession(session, env.RealtimeEvent)
		return
	}
	for _, session := range h.rooms[room] {
		sendToSession(session, env.RealtimeEvent)
	}
}

func (h *RealtimeHub) publish(room string, event RealtimeEvent) {
	h.deliver(room, event)
	if h.redis == nil || h.isClosed() {
		return
	}
	data, err := json.Marshal(realtimeEnvelope{RealtimeEvent: event, Source: h.id})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(h.hubContext(), time.Second)
	defer cancel()
	if err := h.redis.Publish(ctx, room, data).Err(); err != nil && !h.isClosed() {
		slog.Warn("画布实时通知发送失败，客户端将通过状态校验恢复", "error", err)
	}
}

// receiveRoom 为整个画布房间复用单条 Redis PubSub 订阅，避免每个 WS 连接独占一条 Redis 连接；
// 收到远端 hello 时按房间统一广播本实例在线成员，消除 O(N^2) 广播放大。
func (h *RealtimeHub) receiveRoom(room string, sub *roomSubscription) {
	defer h.wg.Done()
	defer func() {
		sub.cancel()
		_ = sub.pubsub.Close()
	}()
	subCtx := sub.ctx
	if subCtx == nil {
		subCtx = h.hubContext()
	}
	for {
		message, err := sub.pubsub.ReceiveMessage(subCtx)
		if err != nil {
			h.mu.Lock()
			if h.roomSubs[room] == sub {
				delete(h.roomSubs, room)
				for _, session := range h.rooms[room] {
					session.cancel()
				}
			}
			h.mu.Unlock()
			return
		}
		var event realtimeEnvelope
		if json.Unmarshal([]byte(message.Payload), &event) != nil || event.Source == h.id {
			continue
		}
		if event.Type == "hello" {
			h.mu.RLock()
			snapshots := make([]CanvasPresence, 0, len(h.rooms[room]))
			for _, session := range h.rooms[room] {
				snapshots = append(snapshots, session.Snapshot())
			}
			h.mu.RUnlock()
			if len(snapshots) > 0 {
				reply := realtimeEnvelope{
					RealtimeEvent: RealtimeEvent{Type: "peers_snapshot"},
					Source:        h.id,
					TargetPeerID:  event.PeerID,
					Peers:         snapshots,
				}
				if h.helloSlots != nil {
					select {
					case h.helloSlots <- struct{}{}:
						h.wg.Add(1)
						go func(env realtimeEnvelope) {
							defer func() {
								<-h.helloSlots
								h.wg.Done()
							}()
							h.publishEnvelopeRemoteOnly(subCtx, room, env)
						}(reply)
					default:
						// Backpressure fallback: publish inline instead of spawning unbounded goroutines.
						h.publishEnvelopeRemoteOnly(subCtx, room, reply)
					}
				} else {
					h.publishEnvelopeRemoteOnly(subCtx, room, reply)
				}
			}
			continue
		}
		h.deliverEnvelope(room, event)
	}
}

func (h *RealtimeHub) publishEnvelopeRemoteOnly(parentCtx context.Context, room string, env realtimeEnvelope) {
	if h.redis == nil || h.isClosed() {
		return
	}
	data, err := json.Marshal(env)
	if err != nil {
		return
	}
	if parentCtx == nil {
		parentCtx = h.hubContext()
	}
	ctx, cancel := context.WithTimeout(parentCtx, time.Second)
	defer cancel()
	if err := h.redis.Publish(ctx, room, data).Err(); err != nil && !h.isClosed() {
		slog.Warn("画布实时通知发送失败，客户端将通过状态校验恢复", "error", err)
	}
}

func (s *RealtimeSession) ID() string               { return s.peer.ID }
func (s *RealtimeSession) Done() <-chan struct{}    { return s.ctx.Done() }
func (s *RealtimeSession) Snapshot() CanvasPresence { s.mu.Lock(); defer s.mu.Unlock(); return s.peer }

func validPresenceNumber(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && math.Abs(value) <= 1e8
}

func (s *RealtimeSession) Update(cursor *PresencePoint, drag []PresenceNode) error {
	if cursor != nil && (!validPresenceNumber(cursor.X) || !validPresenceNumber(cursor.Y)) {
		return errors.New("光标坐标无效")
	}
	if len(drag) > 100 {
		return errors.New("拖拽预览节点过多")
	}
	seen := make(map[string]bool, len(drag))
	for _, node := range drag {
		if node.ID == "" || len(node.ID) > 160 || seen[node.ID] || !validPresenceNumber(node.X) || !validPresenceNumber(node.Y) || !validPresenceNumber(node.Width) || !validPresenceNumber(node.Height) || node.Width <= 0 || node.Height <= 0 {
			return errors.New("拖拽预览无效")
		}
		seen[node.ID] = true
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("实时连接已关闭")
	}
	s.peer.Cursor, s.peer.Drag, s.peer.UpdatedAt = cursor, drag, time.Now().UnixMilli()
	peer := s.peer
	s.mu.Unlock()
	s.hub.publish(s.room, RealtimeEvent{Type: "peer", Peer: &peer})
	return nil
}

func (s *RealtimeSession) Heartbeat() {
	if !s.renewDeviceNumber() {
		s.cancel()
		return
	}
	// 仅续租在线编号与刷新本地时间戳，不再每 15s 向全房间广播未变更的 peer，消除 O(N^2) 心跳风暴。
	s.mu.Lock()
	s.peer.UpdatedAt = time.Now().UnixMilli()
	s.mu.Unlock()
}

func (s *RealtimeSession) Close() {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		s.cancel()
		if s.hub.redis != nil {
			s.releaseDeviceNumber()
		}
		var subToClose *roomSubscription
		s.hub.mu.Lock()
		if _, existed := s.hub.rooms[s.room][s.peer.ID]; existed {
			delete(s.hub.rooms[s.room], s.peer.ID)
			if s.userID != "" && s.hub.perUserCount != nil {
				if s.hub.perUserCount[s.userID] <= 1 {
					delete(s.hub.perUserCount, s.userID)
				} else {
					s.hub.perUserCount[s.userID]--
				}
			}
		}
		if len(s.hub.rooms[s.room]) == 0 {
			delete(s.hub.rooms, s.room)
			subToClose = s.hub.roomSubs[s.room]
			delete(s.hub.roomSubs, s.room)
		}
		s.hub.mu.Unlock()
		if subToClose != nil {
			subToClose.cancel()
			_ = subToClose.pubsub.Close()
		}
		s.hub.publish(s.room, RealtimeEvent{Type: "leave", PeerID: s.peer.ID})
	})
}
