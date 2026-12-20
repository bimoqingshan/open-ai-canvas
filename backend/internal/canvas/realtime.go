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
	mu              sync.RWMutex
	subMu           sync.Mutex
	closed          bool
	ctx             context.Context
	cancel          context.CancelFunc
	wg              sync.WaitGroup
	closeOnce       sync.Once
	rooms           map[string]map[string]*RealtimeSession
	sharedSub       *roomSubscription
	subscribedRooms map[string]bool
	subWaiters      map[string][]chan struct{}
	perUserCount    map[string]int
	helloSlots      chan struct{}
	redis           *redis.Client
	id              string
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
		ctx:             ctx,
		cancel:          cancel,
		rooms:           make(map[string]map[string]*RealtimeSession),
		subscribedRooms: make(map[string]bool),
		subWaiters:      make(map[string][]chan struct{}),
		perUserCount:    make(map[string]int),
		helloSlots:      make(chan struct{}, maxHelloReplyWorkers),
		redis:           client,
		id:              kernel.NewID(),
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
		shared := h.sharedSub
		h.sharedSub = nil
		clear(h.subscribedRooms)
		for room, waiters := range h.subWaiters {
			for _, ch := range waiters {
				close(ch)
			}
			delete(h.subWaiters, room)
		}
		h.mu.Unlock()
		for _, session := range sessions {
			session.cancel()
		}
		if shared != nil {
			shared.cancel()
			_ = shared.pubsub.Close()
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
	if h.redis != nil {
		if err := h.ensureRoomSubscribed(ctx, s.room); err != nil {
			cancel()
			s.releaseDeviceNumber()
			return nil, nil, err
		}
	}
	var peers []CanvasPresence
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		cancel()
		if h.redis != nil {
			s.releaseDeviceNumber()
			h.unsubscribeRoomIfEmpty(s.room)
		}
		return nil, nil, errors.New("画布实时服务正在关闭")
	}
	if len(h.rooms[s.room]) >= 64 || (userID != "" && h.perUserCount[userID] >= maxRealtimeSessionsPerUser) {
		h.mu.Unlock()
		cancel()
		if h.redis != nil {
			s.releaseDeviceNumber()
			h.unsubscribeRoomIfEmpty(s.room)
		}
		return nil, nil, errors.New("此画布打开的窗口过多")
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
	h.mu.Unlock()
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

// ensureRoomSubscribed 将所有画布房间多路复用到单条共享 Redis PubSub 连接上，
// 避免每个活跃房间独占一条 Redis TCP 连接与接收协程。
func (h *RealtimeHub) ensureRoomSubscribed(ctx context.Context, room string) error {
	h.subMu.Lock()
	defer h.subMu.Unlock()

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return errors.New("画布实时服务正在关闭")
	}
	if h.sharedSub != nil && h.subscribedRooms[room] {
		h.mu.Unlock()
		return nil
	}
	shared := h.sharedSub
	h.mu.Unlock()

	if shared == nil {
		subCtx, subCancel := context.WithCancel(h.hubContext())
		pubsub := h.redis.Subscribe(subCtx, room)
		ready, stop := context.WithTimeout(ctx, 3*time.Second)
		_, err := pubsub.Receive(ready)
		stop()
		if err != nil {
			subCancel()
			_ = pubsub.Close()
			return err
		}
		created := &roomSubscription{ctx: subCtx, cancel: subCancel, pubsub: pubsub}
		h.mu.Lock()
		if h.closed {
			h.mu.Unlock()
			subCancel()
			_ = pubsub.Close()
			return errors.New("画布实时服务正在关闭")
		}
		h.sharedSub = created
		h.subscribedRooms[room] = true
		h.wg.Add(1)
		h.mu.Unlock()
		go h.receiveSharedPubSub(created)
		return nil
	}

	waiter := make(chan struct{})
	h.mu.Lock()
	if h.closed || h.sharedSub != shared {
		h.mu.Unlock()
		return errors.New("画布实时订阅已重置，请重试")
	}
	if h.subscribedRooms[room] {
		h.mu.Unlock()
		return nil
	}
	h.subWaiters[room] = append(h.subWaiters[room], waiter)
	h.mu.Unlock()

	ready, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	if err := shared.pubsub.Subscribe(ready, room); err != nil {
		h.removeSubWaiter(room, waiter)
		return err
	}
	select {
	case <-waiter:
		h.mu.RLock()
		ok := !h.closed && h.sharedSub == shared && h.subscribedRooms[room]
		h.mu.RUnlock()
		if !ok {
			return errors.New("画布实时订阅连接已断开")
		}
		return nil
	case <-ready.Done():
		h.removeSubWaiter(room, waiter)
		return ready.Err()
	}
}

func (h *RealtimeHub) removeSubWaiter(room string, target chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	waiters := h.subWaiters[room]
	for i, ch := range waiters {
		if ch == target {
			waiters = append(waiters[:i], waiters[i+1:]...)
			break
		}
	}
	if len(waiters) == 0 {
		delete(h.subWaiters, room)
	} else {
		h.subWaiters[room] = waiters
	}
}

func (h *RealtimeHub) unsubscribeRoomIfEmpty(room string) {
	if h.redis == nil {
		return
	}
	h.subMu.Lock()
	defer h.subMu.Unlock()

	h.mu.Lock()
	if len(h.rooms[room]) > 0 || h.sharedSub == nil || !h.subscribedRooms[room] {
		h.mu.Unlock()
		return
	}
	shared := h.sharedSub
	delete(h.subscribedRooms, room)
	h.mu.Unlock()

	unsubCtx, cancel := context.WithTimeout(h.hubContext(), time.Second)
	defer cancel()
	_ = shared.pubsub.Unsubscribe(unsubCtx, room)
}

// receiveSharedPubSub 通过单条共享 Redis PubSub 连接接收所有房间消息，
// 按 message.Channel 分发，并在收到远端 hello 时按房间统一广播本实例在线成员。
func (h *RealtimeHub) receiveSharedPubSub(sub *roomSubscription) {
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
		raw, err := sub.pubsub.Receive(subCtx)
		if err != nil {
			var toCancel []*RealtimeSession
			h.mu.Lock()
			if h.sharedSub == sub {
				h.sharedSub = nil
				clear(h.subscribedRooms)
				for room, waiters := range h.subWaiters {
					for _, ch := range waiters {
						close(ch)
					}
					delete(h.subWaiters, room)
				}
				for _, members := range h.rooms {
					for _, session := range members {
						toCancel = append(toCancel, session)
					}
				}
			}
			h.mu.Unlock()
			for _, session := range toCancel {
				session.cancel()
			}
			return
		}
		switch msg := raw.(type) {
		case *redis.Subscription:
			if msg.Kind == "subscribe" {
				h.mu.Lock()
				if h.sharedSub == sub {
					h.subscribedRooms[msg.Channel] = true
					for _, ch := range h.subWaiters[msg.Channel] {
						close(ch)
					}
					delete(h.subWaiters, msg.Channel)
				}
				h.mu.Unlock()
			}
		case *redis.Message:
			room := msg.Channel
			var event realtimeEnvelope
			if json.Unmarshal([]byte(msg.Payload), &event) != nil || event.Source == h.id {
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
							go func(targetRoom string, env realtimeEnvelope) {
								defer func() {
									<-h.helloSlots
									h.wg.Done()
								}()
								h.publishEnvelopeRemoteOnly(subCtx, targetRoom, env)
							}(room, reply)
						default:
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
		roomEmpty := false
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
			roomEmpty = true
		}
		s.hub.mu.Unlock()
		if roomEmpty {
			s.hub.unsubscribeRoomIfEmpty(s.room)
		}
		s.hub.publish(s.room, RealtimeEvent{Type: "leave", PeerID: s.peer.ID})
	})
}
