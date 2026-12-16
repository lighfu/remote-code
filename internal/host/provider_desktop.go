package host

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	gomaps "maps"
	"net"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type desktopAsk struct {
	sid, thread, reply string
	rawID              any
	params             M
}
type desktopBinding struct {
	sid, parent, owner string
	state              M
	revision           float64
	items              map[string]codexObservedItem
	aliases            map[string]string
	children           map[string]string
	ready              chan struct{}
	resync             bool
}
type providerDesktop struct {
	p                                         *nativeProvider
	startMu, writeMu, mu, projectMu, followMu sync.Mutex
	conn                                      net.Conn
	clientID                                  string
	pending                                   map[string]chan providerReply
	follows                                   map[string]*desktopBinding
	historyChildren                           map[string]bool
	asks                                      map[string]*desktopAsk // nil marks a reply still present on the desktop
	closed                                    bool
	dial                                      func(context.Context) (net.Conn, error)
}

var desktopThreadID = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9-]{27}$`)

const desktopMaxFrameSize = 32 * 1024 * 1024

func (p *nativeProvider) desktopClient() *providerDesktop {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.desktop == nil {
		p.desktop = &providerDesktop{p: p, pending: map[string]chan providerReply{}, follows: map[string]*desktopBinding{}, historyChildren: map[string]bool{}, asks: map[string]*desktopAsk{}, clientID: "initializing-client", dial: desktopDial}
	}
	return p.desktop
}
func (p *nativeProvider) existingDesktop() *providerDesktop {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.desktop
}
func (p *nativeProvider) closeDesktop() {
	if d := p.existingDesktop(); d != nil {
		d.close()
	}
}
func (d *providerDesktop) start(ctx context.Context) error {
	d.startMu.Lock()
	defer d.startMu.Unlock()
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return errors.New("Connection to Codex Desktop has ended")
	}
	if d.conn != nil && d.clientID != "initializing-client" {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := d.dial(cctx)
	if err != nil {
		return err
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		_ = conn.Close()
		return errors.New("Connection to Codex Desktop has ended")
	}
	d.conn = conn
	d.clientID = "initializing-client"
	d.mu.Unlock()
	go d.read(conn)
	reply, err := d.requestRaw(cctx, conn, "initialize", M{"clientType": "remote-code"}, 0, "", 5*time.Second)
	id := S(providerMap(reply["result"]), "clientId")
	if err == nil && id == "" {
		err = errors.New("Invalid Codex Desktop initialization")
	}
	if err != nil {
		d.fail(conn, err)
		return err
	}
	d.mu.Lock()
	if d.conn != conn {
		d.mu.Unlock()
		return errors.New("Codex Desktop connection changed")
	}
	d.clientID = id
	d.mu.Unlock()
	return nil
}
func (d *providerDesktop) write(conn net.Conn, message M) error {
	raw, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if len(raw) == 0 || len(raw) > desktopMaxFrameSize {
		return errors.New("Codex Desktop frame is too large")
	}
	frame := make([]byte, len(raw)+4)
	binary.LittleEndian.PutUint32(frame, uint32(len(raw)))
	copy(frame[4:], raw)
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	if conn == nil {
		return errors.New("Not connected to Codex Desktop")
	}
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	for len(frame) > 0 {
		n, e := conn.Write(frame)
		if e != nil {
			d.fail(conn, e)
			return e
		}
		frame = frame[n:]
	}
	return nil
}
func (d *providerDesktop) requestRaw(ctx context.Context, expected net.Conn, method string, params M, version int, owner string, timeout time.Duration) (M, error) {
	id := NewID()
	ch := make(chan providerReply, 1)
	d.mu.Lock()
	conn, client := d.conn, d.clientID
	if conn == nil {
		d.mu.Unlock()
		return nil, errors.New("Not connected to Codex Desktop")
	}
	if expected != nil && conn != expected {
		d.mu.Unlock()
		return nil, errors.New("Codex Desktop connection changed")
	}
	d.pending[id] = ch
	d.mu.Unlock()
	defer takeProviderReply(&d.mu, &d.pending, id)
	message := M{"type": "request", "requestId": id, "sourceClientId": client, "version": version, "method": method, "params": params, "timeoutMs": timeout.Milliseconds()}
	if owner != "" {
		message["targetClientId"] = owner
	}
	if err := d.write(conn, message); err != nil {
		return nil, err
	}
	reply, err := awaitProviderReply(ctx, ch, time.After(timeout), "Codex Desktop request timed out")
	if err == nil {
		if kind := S(reply, "resultType"); kind == "error" {
			err = errors.New("Codex Desktop: " + S(reply, "error"))
		} else if kind != "success" || S(reply, "method") != method {
			err = errors.New("Codex Desktop response method mismatch")
		}
	}
	return reply, err
}
func (d *providerDesktop) read(conn net.Conn) (err error) {
	defer func() {
		if err != nil {
			d.fail(conn, err)
		}
	}()
	for {
		var header [4]byte
		if _, err := io.ReadFull(conn, header[:]); err != nil {
			return err
		}
		size := binary.LittleEndian.Uint32(header[:])
		if size == 0 || size > desktopMaxFrameSize {
			return errors.New("Invalid Codex Desktop frame length")
		}
		raw := make([]byte, size)
		if _, err := io.ReadFull(conn, raw); err != nil {
			return err
		}
		message, err := decodeJSON[M](raw, nil)
		if err != nil {
			return errors.New("Invalid Codex Desktop frame")
		}
		d.mu.Lock()
		current := d.conn == conn
		d.mu.Unlock()
		if !current {
			return nil
		}
		switch S(message, "type") {
		case "response":
			if ch := takeProviderReply(&d.mu, &d.pending, S(message, "requestId")); ch != nil {
				ch <- providerReply{value: message}
			}
		case "client-discovery-request":
			_ = d.write(conn, M{"type": "client-discovery-response", "requestId": message["requestId"], "response": M{"canHandle": false}})
		case "request":
			_ = d.write(conn, M{"type": "response", "requestId": message["requestId"], "resultType": "error", "error": "no-handler-for-request"})
		case "broadcast":
			d.receive(conn, message)
		}
	}
}
func (d *providerDesktop) fail(conn net.Conn, reason error) {
	d.mu.Lock()
	if d.conn != conn {
		d.mu.Unlock()
		return
	}
	d.conn = nil
	d.clientID = "initializing-client"
	pending := d.pending
	d.pending = map[string]chan providerReply{}
	sids := d.clearOwnersLocked("", true)
	closed := d.closed
	d.mu.Unlock()
	_ = conn.Close()
	for _, ch := range pending {
		select {
		case ch <- providerReply{err: reason}:
		default:
		}
	}
	d.markOffline(sids, !closed)
}
func (d *providerDesktop) clearOwnersLocked(owner string, all bool) map[string]bool {
	sids := map[string]bool{}
	for _, b := range d.follows {
		if all || b.owner == owner {
			b.owner, b.state = "", nil
			b.resync = b.resync && !all
			sids[b.sid] = true
		}
	}
	return sids
}
func (d *providerDesktop) markOffline(sids map[string]bool, retry bool) {
	for sid := range sids {
		d.p.store.Update(sid, M{"live": false}, false)
	}
	if retry && len(sids) > 0 {
		go d.reconnect()
	}
}
func (d *providerDesktop) reconnect() {
retry:
	for {
		time.Sleep(5 * time.Second)
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return
		}
		follows := gomaps.Clone(d.follows)
		gomaps.DeleteFunc(follows, func(_ string, b *desktopBinding) bool { return b.owner != "" })
		d.mu.Unlock()
		for id, b := range follows {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			err := d.follow(ctx, id, b.sid, b.parent)
			cancel()
			if err != nil {
				continue retry
			}
		}
		return
	}
}
func (d *providerDesktop) setFollowing(id, owner string, following bool) error {
	d.mu.Lock()
	conn, client := d.conn, d.clientID
	d.mu.Unlock()
	return d.write(conn, M{"type": "broadcast", "method": "thread-stream-following-changed", "version": 1, "sourceClientId": client, "targetClientIds": []string{owner},
		"params": M{"hostId": "local", "conversationId": id, "following": following}})
}
func (d *providerDesktop) findOwner(ctx context.Context, id string) (string, error) {
	if err := d.start(ctx); err != nil {
		return "", err
	}
	reply, err := d.requestRaw(ctx, nil, "thread-owner-discovery", M{"hostId": "local", "conversationId": id}, 1, "", 5*time.Second)
	if err != nil && strings.Contains(err.Error(), "no-client-found") {
		return "", nil
	}
	return S(reply, "handledByClientId"), err
}
func (d *providerDesktop) follow(ctx context.Context, id, sid, parent string) error {
	d.followMu.Lock()
	defer d.followMu.Unlock()
	d.mu.Lock()
	b := d.follows[id]
	if b != nil && b.owner != "" && b.state != nil && b.ready == nil && d.conn != nil {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()
	owner, err := d.findOwner(ctx, id)
	if err != nil {
		return err
	}
	if owner == "" {
		return errors.New("Codex Desktop with this conversation open not found")
	}
	d.mu.Lock()
	b = d.follows[id]
	if b == nil {
		b = &desktopBinding{sid: sid, parent: parent}
		d.follows[id] = b
	}
	b.owner = owner
	b.state = nil
	b.revision = -1
	b.ready = make(chan struct{})
	ready := b.ready
	d.mu.Unlock()
	if err = d.setFollowing(id, owner, true); err != nil {
		return err
	}
	select {
	case <-ready:
		d.mu.Lock()
		valid := d.follows[id] == b && b.owner == owner && b.state != nil
		d.mu.Unlock()
		if !valid {
			return errors.New("Codex Desktop subscription target changed")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(10 * time.Second):
		return errors.New("Timed out receiving conversation from Codex Desktop")
	}
}
func (d *providerDesktop) receive(conn net.Conn, message M) {
	d.projectMu.Lock()
	defer d.projectMu.Unlock()
	params := providerMap(message["params"])
	targets := providerAnswerList(message["targetClientIds"])
	d.mu.Lock()
	if d.conn != conn || message["targetClientIds"] != nil && !slices.Contains(targets, d.clientID) {
		d.mu.Unlock()
		return
	}
	method := S(message, "method")
	if method == "client-status-changed" && S(params, "status") == "disconnected" {
		sids := d.clearOwnersLocked(S(params, "clientId"), false)
		d.mu.Unlock()
		d.markOffline(sids, true)
		return
	}
	if method != "thread-stream-state-changed" || S(params, "hostId") != "local" {
		d.mu.Unlock()
		return
	}
	id := S(params, "conversationId")
	b := d.follows[id]
	if b == nil || b.owner == "" || b.owner != S(message, "sourceClientId") {
		d.mu.Unlock()
		return
	}
	if N(message, "version") != 13 {
		b.owner = ""
		b.state = nil
		d.mu.Unlock()
		d.p.store.Update(b.sid, M{"live": false}, false)
		return
	}
	change := providerMap(params["change"])
	state, revision, ok := desktopApplyChange(b.state, b.revision, change)
	if !ok {
		if b.resync {
			d.mu.Unlock()
			return
		}
		b.resync = true
		owner := b.owner
		d.mu.Unlock()
		_ = d.setFollowing(id, owner, false)
		d.mu.Lock()
		b.state = nil
		b.revision = -1
		d.mu.Unlock()
		_ = d.setFollowing(id, owner, true)
		return
	}
	b.state = state
	b.revision = revision
	b.resync = false
	ready := b.ready
	d.mu.Unlock()
	d.project(id, b, state)
	if ready != nil {
		d.mu.Lock()
		if b.ready == ready {
			close(ready)
			b.ready = nil
		}
		d.mu.Unlock()
	}
}
func desktopApplyChange(current M, revision float64, change M) (M, float64, bool) {
	next, ok := desktopPatchNumber(change["revision"])
	if !ok {
		return nil, revision, false
	}
	if current != nil && next <= revision {
		return current, revision, true
	}
	if S(change, "type") == "snapshot" {
		state, ok := change["conversationState"].(map[string]any)
		return state, next, ok
	}
	if S(change, "type") != "patches" || current == nil || N(change, "baseRevision") != revision {
		return nil, revision, false
	}
	patches, ok := change["patches"].([]any)
	if !ok || len(patches) > 20000 {
		return nil, revision, false
	}
	var result any = current
	for _, raw := range patches {
		patch, ok := raw.(map[string]any)
		if !ok {
			return nil, revision, false
		}
		op := S(patch, "op")
		path, hasPath := patch["path"].([]any)
		value, hasValue := patch["value"]
		if !hasPath || len(path) > 128 || (!hasValue && op != "remove") ||
			(op != "add" && op != "replace" && op != "remove") {
			return nil, revision, false
		}
		if _, isState := value.(M); len(path) == 0 && (op != "replace" || !isState) {
			return nil, revision, false
		}
		result, ok = desktopPatchAt(result, path, op, value)
		if !ok {
			return nil, revision, false
		}
	}
	state, ok := result.(map[string]any)
	return state, next, ok
}
func desktopPatchNumber(value any) (float64, bool) {
	number, ok := value.(float64)
	return number, ok && number >= 0 && number == float64(int64(number))
}

func desktopPatchAt(current any, path []any, op string, value any) (any, bool) {
	if len(path) == 0 {
		return value, true
	}
	key, isKey := path[0].(string)
	number, isNumber := desktopPatchNumber(path[0])
	if !isKey && !isNumber {
		return nil, false
	}
	last := len(path) == 1
	switch container := current.(type) {
	case M:
		if !isKey {
			key = fmt.Sprint(int64(number))
		} else if desktopReservedKey(key) {
			return nil, false
		}
		child, ok := desktopPatchAt(container[key], path[1:], op, value)
		if !ok {
			return nil, false
		}
		next := make(M, len(container))
		gomaps.Copy(next, container)
		if last && op == "remove" {
			delete(next, key)
		} else {
			next[key] = child
		}
		return next, true
	case []any:
		index := int(number)
		inserting := last && op == "add"
		if inserting && key == "-" {
			index = len(container)
		} else if isKey {
			return nil, false
		}
		if index < 0 || index > len(container) || index == len(container) && !inserting {
			return nil, false
		}
		next := slices.Clone(container)
		switch {
		case inserting:
			next = slices.Insert(next, index, value)
		case last && op == "remove":
			next = slices.Delete(next, index, index+1)
		default:
			child, ok := desktopPatchAt(container[index], path[1:], op, value)
			if !ok {
				return nil, false
			}
			next[index] = child
		}
		return next, true
	}
	return nil, false
}
func desktopReservedKey(key string) bool {
	return key == "__proto__" || key == "constructor" || key == "prototype"
}
func desktopTurns(state M) []M {
	history := providerMap(state["turnHistory"])
	if S(history, "kind") != "canonical" {
		return providerRows(state["turns"])
	}
	data := providerMap(history["history"])
	entities := providerMap(data["entitiesByKey"])
	result := []M{}
	seen := map[string]bool{}
	for _, island := range providerRows(data["islands"]) {
		for _, entry := range providerRows(island["entries"]) {
			key := S(entry, "value")
			if seen[key] || desktopReservedKey(key) {
				continue
			}
			if value, ok := entities[key].(map[string]any); ok {
				result = append(result, value)
				seen[key] = true
			}
		}
	}
	return result
}
func desktopMessages(items []M) []M {
	ordinary := map[string]M{}
	steeringReceipts := map[string]string{}
	for _, item := range items {
		switch S(item, "type") {
		case "userMessage":
			if id := S(item, "id"); id != "" {
				ordinary["id:"+id] = item
			}
			if client := S(item, "clientId"); client != "" {
				ordinary["client:"+client] = item
			}
		case "steeringUserMessage":
			id, client := S(item, "serverUserMessageId"), desktopMessageClientID(item)
			if desktopAcceptedSteering(item) && id != "" && client != "" {
				steeringReceipts[id] = client
			}
		}
	}
	seen := map[string]bool{}
	result := []M{}
	for _, item := range items {
		if S(item, "type") == "steeringUserMessage" {
			if !desktopAcceptedSteering(item) {
				continue
			}
			item = clone(item)
			item["type"] = "userMessage"
			item["content"] = item["input"]
			if id := S(item, "serverUserMessageId"); id != "" {
				item["id"] = id
			}
			item["clientId"] = item["clientUserMessageId"]
			if id := S(item, "serverClientUserMessageId"); id != "" {
				item["clientId"] = id
			}
			restore := providerMap(item["restoreMessage"])
			if at := N(restore, "acceptedAtMs"); at > 0 {
				item["startedAtMs"] = at
			} else if created := restore["createdAt"]; created != nil {
				item["startedAtMs"] = providerStamp(created)
			}
		}
		if S(item, "type") == "userMessage" {
			receipt := desktopMessageClientID(item)
			if original := firstProviderMap(ordinary["id:"+S(item, "id")], ordinary["client:"+S(item, "clientId")]); len(original) > 0 {
				item = original
			}
			if original := steeringReceipts[S(item, "id")]; original != "" {
				receipt = original
			}
			if receipt != "" {
				item = clone(item)
				item["remoteCodeClientMessageId"] = receipt
			}
			client := S(item, "clientId")
			id := "id:" + S(item, "id")
			if seen[id] || seen["client:"+client] {
				continue
			}
			seen[id] = true
			if client != "" {
				seen["client:"+client] = true
			}
		}
		result = append(result, item)
	}
	return result
}

func desktopAcceptedSteering(item M) bool {
	return S(item, "status") == "accepted" && item["input"] != nil
}

func desktopMessageClientID(item M) string {
	for _, client := range []string{S(item, "clientUserMessageId"), S(providerMap(item["restoreMessage"]), "id"), S(item, "clientId")} {
		if desktopThreadID.MatchString(client) {
			return client
		}
	}
	return ""
}
func (d *providerDesktop) project(thread string, b *desktopBinding, state M) {
	rec := d.p.store.infoRecord(b.sid)
	if rec == nil {
		return
	}
	turns := recentCodexTurns(desktopTurns(state))
	if b.aliases == nil {
		b.aliases = map[string]string{}
	}
	if b.children == nil {
		b.children = map[string]string{}
	}
	root := S(rec.Info, "externalId")
	if b.parent == "" {
		root = thread
	}
	ownerPath := d.agentActivityOwnerPath(state, b.sid, b.parent)
	add := func(sid string, entry M) M {
		if b.parent == "" {
			entry["parent"] = nil
		}
		return d.p.store.addDesktopEntry(sid, entry)
	}
	type projectionItem struct {
		codexObservedItem
		turnStart float64
	}
	var history []projectionItem
	items := map[string]codexObservedItem{}
	presentTurns := map[string]bool{}
	questionItems := map[string]bool{}
	for _, turn := range turns {
		turnID := cmp.Or(S(turn, "turnId"), S(turn, "id"))
		if turnID != "" {
			presentTurns[turnID] = true
		}
		turnCompleted := codexTurnCompletion(turn, true)
		turnStart := N(turn, "turnStartedAtMs")
		for _, item := range codexTurnItems(turn, true) {
			id := S(item, "id")
			kind := S(item, "type")
			if kind == "collabAgentToolCall" && S(item, "tool") == "spawnAgent" {
				for _, child := range codexAgentItemThreads(item) {
					if card := b.children[child]; card == "" {
						b.children[child] = id
					} else if card != id {
						b.aliases[id] = card
					}
				}
			}
			if id == "" {
				continue
			}
			if kind == "agentMessage" || kind == "plan" {
				questionItems[id] = len(providerRows(item["questions"])) > 0
			}
			completed := turnCompleted(item) || slices.Contains([]string{"completed", "failed", "declined"}, S(item, "status"))
			observed := codexObservedItem{item, turnID, completed}
			items[id] = observed
			history = append(history, projectionItem{observed, turnStart})
		}
	}
	for _, observed := range history {
		item, completed := observed.item, observed.completed
		id, kind := S(item, "id"), S(item, "type")
		// Desktop patches copy the changed path. Unchanged item maps retain their
		// identity; full snapshots are compared by value on reconnect.
		if prev, ok := b.items[id]; ok && prev.completed == completed && reflect.DeepEqual(prev.item, item) {
			continue
		}
		entryID := cmp.Or(b.aliases[id], id)
		if kind == "userMessage" && entryID == id && !d.p.hasEntry(b.sid, id) {
			if clientID := codexClientMessageID(item); clientID != "" && items[clientID].item == nil && d.p.hasEntry(b.sid, clientID) {
				entryID = clientID
				b.aliases[id] = entryID
			}
		}
		statusAt := codexAgentItemStatusAt(item)
		at := observed.turnStart
		useTurnStart := N(item, "startedAtMs") == 0 && at > 0
		if entryID != id || useTurnStart {
			item = clone(item)
			item["id"] = entryID
			if useTurnStart {
				item["startedAtMs"] = at
			}
		}
		if kind == "userMessage" && b.parent == "" {
			entry := codexUserEntry(item, providerText(item["content"]))
			if client := S(item, "remoteCodeClientMessageId"); client != "" {
				entry["clientMessageId"] = client
			}
			if S(entry, "text") != "" || entry["media"] != nil {
				add(b.sid, entry)
			}
			continue
		}
		if kind == "subAgentActivity" {
			activityThread := cmp.Or(S(item, "threadId"), S(item, "agentThreadId"))
			child := codexAgentActivityChild(item, thread, root, ownerPath, b.children[activityThread] != "")
			if child == "" {
				continue
			}
			card := b.children[child]
			if card == "" {
				card = "agent:" + child
				b.children[child] = card
			}
			b.aliases[id] = card
			entry := d.p.codexAgentActivityEntry(b.sid, card, child, item, statusAt, true)
			entry["parent"] = b.parent
			add(b.sid, entry)
			go d.followChild(child, b.sid, card)
			continue
		}
		d.p.projectCodexItem(b.sid, item, completed, b.parent, add, true)
		if kind == "collabAgentToolCall" && S(item, "tool") == "spawnAgent" {
			for _, child := range codexAgentItemThreads(item) {
				go d.followChild(child, b.sid, entryID)
			}
		}
		d.p.store.patchCodexAgentStates(b.sid, item, statusAt, 180, func(child string) string { return b.children[child] })
	}
	var completedItems []M
	for _, observed := range history {
		if !observed.completed {
			continue
		}
		item := observed.item
		if alias := b.aliases[S(item, "id")]; alias != "" {
			item = clone(item)
			item["id"] = alias
		}
		completedItems = append(completedItems, item)
	}
	d.p.store.retireCodexInlineQuestionsFromHistory(b.sid, b.parent, completedItems)
	if b.parent == "" {
		currentEntries := map[string]M{}
		var entryOrder []string
		for _, observed := range history {
			id := S(observed.item, "id")
			entryID := cmp.Or(b.aliases[id], id)
			entryOrder = append(entryOrder, entryID)
			currentEntries[entryID] = nil
			if questionItems[id] {
				questionID := "ask-" + entryID
				entryOrder = append(entryOrder, questionID)
				currentEntries[questionID] = nil
			}
		}
		removed := map[string]bool{"agent:" + thread: true}
		for id, previous := range b.items {
			// A missing turn can simply be outside the newly streamed history window.
			if items[id].item != nil || !presentTurns[previous.turn] {
				continue
			}
			entryID := cmp.Or(b.aliases[id], id)
			if _, current := currentEntries[entryID]; !current {
				removed[entryID] = true
				removed["ask-"+entryID] = true
			}
		}
		d.p.store.reconcileCodexEntries(b.sid, entryOrder, currentEntries, removed, 0)
	}
	b.items = items
	if b.parent != "" {
		d.p.reconcileCodexAgentCard(b.sid, b.parent, thread, S(providerMap(state["threadRuntimeStatus"]), "type"), turns)
		return
	}
	pending := d.projectRequests(thread, b.sid, providerRows(state["requests"]))
	status := "idle"
	if desktopStateRunning(state, turns) {
		status = "running"
	}
	if pending > 0 {
		status = "waiting"
	}
	patch := M{"desktop": true, "watching": false, "live": true, "pending": pending, "status": status}
	applyCodexHistoryMetadata(patch, rec.Info, state, "title")
	settings := providerMap(state["latestThreadSettings"])
	patch["effort"] = state["latestReasoningEffort"]
	if effort, ok := settings["effort"]; ok {
		patch["effort"] = effort
	}
	applyCodexModelSettings(patch, settings, S(state, "latestModel"))
	permissions := providerMap(state["currentPermissions"])
	if len(permissions) > 0 {
		patch["mode"] = codexModeFromSettings(permissions["approvalPolicy"], permissions["sandboxPolicy"])
	}
	usage := providerMap(state["latestTokenUsageInfo"])
	if window := codexUsageContext(usage, firstProviderMap(usage["last"], usage["lastTokenUsage"])); window != nil {
		patch["context"] = window
	}
	d.p.store.Update(b.sid, patch, false)
	d.p.store.recordCodexLiveUsage(b.sid, thread, usage)
}

func (d *providerDesktop) agentActivityOwnerPath(state M, sid, parent string) string {
	if agentPath := codexAgentPath(S(state, "agentPath")); agentPath != "" {
		return agentPath
	}
	if parent == "" {
		return "/root"
	}
	return d.p.codexAgentOwnerPath(sid, parent)
}

func (p *nativeProvider) codexAgentOwnerPath(sid, parent string) string {
	store := p.store
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.loadTimelineLocked(sid) != nil {
		return ""
	}
	return S(store.records[sid].entry(parent), "codexAgentPath")
}

func (d *providerDesktop) followChild(thread, sid, parent string) {
	if !desktopThreadID.MatchString(thread) || thread == d.p.codexRootThread(sid) {
		return
	}
	d.mu.Lock()
	if d.closed || len(d.follows)+len(d.historyChildren) >= 96 || d.historyChildren[thread] || d.follows[thread] != nil {
		d.mu.Unlock()
		return
	}
	d.follows[thread] = &desktopBinding{sid: sid, parent: parent}
	d.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	if err := d.follow(ctx, thread, sid, parent); err == nil {
		return
	}
	d.mu.Lock()
	delete(d.follows, thread)
	d.historyChildren[thread] = true
	d.mu.Unlock()
	defer func() { d.mu.Lock(); delete(d.historyChildren, thread); d.mu.Unlock() }()
	for {
		d.mu.Lock()
		closed := d.closed
		d.mu.Unlock()
		store := d.p.store
		store.mu.Lock()
		rec := store.records[sid]
		if closed || rec == nil || store.loadTimelineLocked(sid) != nil {
			store.mu.Unlock()
			return
		}
		root, active := S(rec.Info, "externalId"), false
		for _, entry := range slices.Backward(rec.Entries) {
			if S(entry, "id") == parent {
				active = S(entry, "status") == "running"
				break
			}
		}
		store.mu.Unlock()
		cctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		meta, turns, err := d.p.readCodexHistory(cctx, thread)
		if err == nil {
			ownerPath := d.agentActivityOwnerPath(nil, sid, parent)
			replayCodexTurns(turns, false, false, func(item M, completed bool) {
				if S(item, "type") != "subAgentActivity" || codexAgentActivityChild(item, thread, root, ownerPath, false) != "" {
					d.p.projectCodexItem(sid, item, completed, parent, d.p.store.addDesktopEntry, true)
				}
			})
		}
		stop()
		d.p.reconcileCodexAgentCard(sid, parent, thread, S(providerMap(meta["status"]), "type"), turns)
		if !active {
			return
		}
		time.Sleep(2 * time.Second)
	}
}

func (d *providerDesktop) projectRequests(thread, sid string, requests []M) int {
	present := map[string]bool{}
	for _, req := range requests {
		raw := req["id"]
		switch raw.(type) {
		case string, float64:
		default:
			continue
		}
		key := fmt.Sprintf("desktop:%s:%T:%v", thread, raw, raw)
		present[key] = true
		d.mu.Lock()
		_, exists := d.asks[key]
		d.mu.Unlock()
		if exists {
			continue
		}
		params := providerMap(req["params"])
		entry := M{"id": key, "requestId": key, "status": "pending"}
		var reply string
		switch S(req, "method") {
		case "item/commandExecution/requestApproval":
			reply = "thread-follower-command-approval-decision"
			providerMerge(entry, M{"kind": "approval", "tool": "command", "title": S(params, "command"), "detail": S(params, "command"), "text": S(params, "reason"), "options": codexApprovalOptions()})
		case "item/fileChange/requestApproval":
			reply = "thread-follower-file-approval-decision"
			providerMerge(entry, M{"kind": "approval", "tool": "fileChange", "title": "File changes", "text": S(params, "reason"), "options": codexApprovalOptions()})
		case codexPermissionRequest:
			reply = "thread-follower-permissions-request-approval-response"
			providerMerge(entry, M{"kind": "approval", "tool": "permissions", "title": "Additional permissions", "detail": providerPretty(params["permissions"]), "text": S(params, "reason"), "options": []M{{"id": "turn", "label": "Allow once", "kind": "allow"}, {"id": "session", "label": "Allow for this session", "kind": "allowAlways"}, {"id": "decline", "label": "Reject", "kind": "deny"}}})
		case codexUserInputRequest:
			reply = "thread-follower-submit-user-input"
			entry["kind"] = "question"
			entry["questions"] = providerQuestionRows(params, true)
		default:
			continue
		}
		d.p.store.Add(sid, entry)
		d.mu.Lock()
		d.asks[key] = &desktopAsk{sid: sid, thread: thread, rawID: raw, reply: reply, params: params}
		d.mu.Unlock()
	}
	d.mu.Lock()
	pending, removed := d.pendingAsksLocked(sid, thread, present)
	d.mu.Unlock()
	for _, key := range removed {
		d.p.store.Patch(sid, key, M{"status": "resolved", "choice": "Answered on PC"})
	}
	return pending
}

// Only a Desktop snapshot retires requests and clears their reply markers.
func (d *providerDesktop) pendingAsksLocked(sid, thread string, present map[string]bool) (pending int, removed []string) {
	prefix := "desktop:" + thread + ":"
	for key, ask := range d.asks {
		switch {
		case ask == nil:
			if present != nil && !present[key] && strings.HasPrefix(key, prefix) {
				delete(d.asks, key)
			}
		case ask.sid == sid:
			if present == nil || present[key] {
				pending++
			} else {
				removed = append(removed, key)
				delete(d.asks, key)
			}
		}
	}
	return
}

var desktopRequestVersions = map[string]int{"thread-follower-start-turn": 2, "thread-follower-steer-turn": 1, "thread-follower-interrupt-turn": 4, "thread-follower-load-complete-history": 1, "thread-follower-update-thread-settings": 2, "thread-follower-read-model-settings": 1, "thread-follower-compact-thread": 1, "thread-follower-command-approval-decision": 1, "thread-follower-file-approval-decision": 1, "thread-follower-submit-user-input": 1, "thread-follower-permissions-request-approval-response": 1, "thread-follower-submit-mcp-server-elicitation-response": 1}

func (d *providerDesktop) request(ctx context.Context, thread, method string, params M) (M, error) {
	version, ok := desktopRequestVersions[method]
	if !ok {
		return nil, errors.New("Unsupported Codex Desktop operation")
	}
	d.mu.Lock()
	b := d.follows[thread]
	if d.closed || b == nil || b.owner == "" || d.conn == nil {
		d.mu.Unlock()
		return nil, errors.New("Please check connection to Codex Desktop")
	}
	owner, conn := b.owner, d.conn
	d.mu.Unlock()
	params = clone(params)
	params["conversationId"] = thread
	reply, err := d.requestRaw(ctx, conn, method, params, version, owner, 30*time.Second)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	valid := d.follows[thread] == b && b.owner == owner && d.conn == conn && S(reply, "handledByClientId") == owner
	d.mu.Unlock()
	if !valid {
		return nil, errors.New("Connection to Codex Desktop changed; could not verify operation result")
	}
	return providerMap(reply["result"]), nil
}
func (p *nativeProvider) discoverCodexDesktopOwner(ctx context.Context, sid, thread string) (bool, error) {
	owner, err := p.desktopClient().findOwner(ctx, thread)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || desktopEndpointMissing(err) {
			return false, nil
		}
		return false, fmt.Errorf("Could not verify Codex Desktop ownership: %w", err)
	}
	if owner != "" {
		p.store.Update(sid, M{"desktop": true}, false)
	}
	return owner != "", nil
}

func (p *nativeProvider) tryDesktop(ctx context.Context, rec *Record) (bool, error) {
	if p.name != "codex" || !desktopThreadID.MatchString(S(rec.Info, "externalId")) {
		return false, nil
	}
	sid, thread := S(rec.Info, "id"), S(rec.Info, "externalId")
	if !B(rec.Info, "desktop") {
		owned, err := p.discoverCodexDesktopOwner(ctx, sid, thread)
		if err != nil || !owned {
			return false, err
		}
	}
	if err := p.desktopClient().follow(ctx, thread, sid, ""); err != nil {
		p.store.Update(sid, M{"live": false}, false)
		return false, fmt.Errorf("Please check connection to Codex Desktop. The conversation will not resume in another process: %w", err)
	}
	return true, nil
}
func (p *nativeProvider) desktopDo(ctx context.Context, action string, rec *Record, body M) (any, error) {
	d := p.desktopClient()
	thread, sid := S(rec.Info, "externalId"), S(rec.Info, "id")
	switch action {
	case "importHistory", "rejoin":
		return true, nil
	case "detach":
		d.unfollow(thread)
		p.store.markProviderDisconnected(sid, true)
		return nil, nil
	case "takeover":
		return nil, errors.New("Desktop owns this conversation; close it in Desktop before taking over")
	case "runCommand":
		switch name := S(body, "name"); name {
		case "compact":
			action = "compact"
		case "review":
			return nil, errors.New("Please start reviewing this conversation from Codex Desktop")
		default:
			action = "send"
			body = M{"text": providerCommandText("$", name, S(body, "args"))}
		}
	}
	if err := d.follow(ctx, thread, sid, ""); err != nil {
		return nil, err
	}
	state, err := d.currentState(thread)
	if err != nil {
		return nil, err
	}
	switch action {
	case "send":
		input, _, err := p.promptContent(S(body, "text"), providerRows(body["images"]))
		if err != nil {
			return nil, err
		}
		if B(body, "now") {
			if err := waitCodexIdle(ctx, func() (bool, error) {
				state, err := d.currentState(thread)
				return !desktopStateRunning(state, nil), err
			}); err != nil {
				return nil, err
			}
		}
		client := S(body, "clientMessageId")
		if !desktopThreadID.MatchString(client) {
			client = NewID()
		}
		if !B(body, "now") && desktopStateRunning(state, nil) {
			return d.request(ctx, thread, "thread-follower-steer-turn", M{"clientUserMessageId": client, "input": input, "attachments": []any{}, "restoreMessage": M{"id": client, "input": input, "cwd": rec.Info["cwd"], "context": M{"workspaceRoots": []any{rec.Info["cwd"]}, "attachments": []any{}, "commentAttachments": []any{}}}})
		}
		return d.request(ctx, thread, "thread-follower-start-turn", M{"turnStart": M{"request": M{"threadId": thread, "input": input, "clientUserMessageId": client, "summary": providerSummary(S(rec.Info, "thinking"))}, "context": M{"inheritThreadSettings": true, "attachments": []any{}, "commentAttachments": []any{}}}})
	case "interrupt":
		params := M{"mode": "user-stop"}
		for _, turn := range desktopTurns(state) {
			if S(turn, "status") == "inProgress" {
				params["expectedTurnId"] = turn["turnId"]
			}
		}
		return d.request(ctx, thread, "thread-follower-interrupt-turn", params)
	case "respond":
		return nil, d.respond(ctx, rec, body)
	case "compact":
		return d.request(ctx, thread, "thread-follower-compact-thread", M{})
	case "setMode", "setThinking", "setModel", "setFastMode", "setModelAndFastMode":
		patch, _, _ := sessionSetting(action, body)
		settings := M{}
		on, includesFastMode := patch["fastMode"].(bool)
		switch action {
		case "setMode":
			settings = providerTurnMode(S(patch, "mode"))
		case "setThinking":
			settings["summary"] = providerSummary(S(patch, "thinking"))
		case "setModel", "setModelAndFastMode":
			if model := S(patch, "model"); model != "" {
				settings["model"] = model
			}
			settings["effort"] = patch["effort"]
		}
		if includesFastMode {
			settings["serviceTier"] = codexServiceTier(on)
			if on {
				model := cmp.Or(S(settings, "model"), S(state, "latestModel"), S(rec.Info, "model"))
				if err := p.requireCodexFastMode(ctx, model); err != nil {
					return nil, err
				}
			}
		}
		res, err := d.request(ctx, thread, "thread-follower-update-thread-settings", M{"threadSettings": settings})
		if err != nil {
			return nil, err
		}
		if applied, ok := res["applied"].(bool); !applied && (ok || includesFastMode) {
			return nil, errors.New("Failed to change settings in Codex Desktop")
		}
		p.store.Update(sid, patch, false)
		return nil, nil
	}
	return nil, fmt.Errorf("This setting is not supported by Codex Desktop: %s", action)
}

func (d *providerDesktop) currentState(thread string) (M, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	binding := d.follows[thread]
	if binding == nil || binding.state == nil {
		return nil, errors.New("Please check connection to Codex Desktop")
	}
	// IPC updates replace snapshots and copy the affected paths of patched snapshots.
	return binding.state, nil
}

func desktopStateRunning(state M, turns []M) bool {
	switch S(providerMap(state["threadRuntimeStatus"]), "type") {
	case "active":
		return true
	case "idle":
		return false
	}
	if turns == nil {
		turns = desktopTurns(state)
	}
	return slices.ContainsFunc(turns, func(turn M) bool { return S(turn, "status") == "inProgress" })
}

func (d *providerDesktop) respond(ctx context.Context, rec *Record, body M) error {
	key, sid := S(body, "requestId"), S(rec.Info, "id")
	d.mu.Lock()
	ask := d.asks[key]
	d.mu.Unlock()
	if ask == nil || ask.sid != sid {
		return errors.New("This confirmation is already resolved or belongs to another conversation")
	}
	choice := cmp.Or(S(body, "choice"), "decline")
	params := M{"requestId": ask.rawID}
	switch ask.reply {
	case "thread-follower-permissions-request-approval-response":
		params["response"] = codexConfirmationResponse(codexPermissionRequest, ask.params, nil, choice, choice == "turn" || choice == "session")
	case "thread-follower-submit-user-input":
		answers := M{}
		provided := providerMap(body["answers"])
		for _, question := range providerRows(ask.params["questions"]) {
			id := S(question, "id")
			answers[id] = provided[id]
		}
		params["response"] = codexConfirmationResponse(codexUserInputRequest, nil, answers, "", false)
	default:
		if !slices.Contains([]string{"accept", "acceptForSession", "decline", "cancel"}, choice) {
			return errors.New("Invalid approval option")
		}
		params["decision"] = choice
	}
	if _, err := d.request(ctx, ask.thread, ask.reply, params); err != nil {
		return err
	}
	d.mu.Lock()
	d.asks[key] = nil
	pending, _ := d.pendingAsksLocked(sid, "", nil)
	d.mu.Unlock()
	d.p.store.Patch(sid, key, M{"status": "resolved", "choice": choice, "answers": body["answers"]})
	d.p.store.Update(sid, M{"pending": pending}, false)
	return nil
}

func (d *providerDesktop) unfollow(thread string) {
	d.mu.Lock()
	b := d.follows[thread]
	if b == nil {
		d.mu.Unlock()
		return
	}
	delete(d.follows, thread)
	type subscription struct{ thread, owner string }
	removed := []subscription{{thread, b.owner}}
	for id, child := range d.follows {
		if child.sid == b.sid {
			removed = append(removed, subscription{id, child.owner})
			delete(d.follows, id)
		}
	}
	d.mu.Unlock()
	for _, binding := range removed {
		if binding.owner != "" {
			_ = d.setFollowing(binding.thread, binding.owner, false)
		}
	}
}
func (d *providerDesktop) close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	conn := d.conn
	threads := slices.Collect(gomaps.Keys(d.follows))
	d.mu.Unlock()
	for _, id := range threads {
		d.unfollow(id)
	}
	if conn != nil {
		d.fail(conn, errors.New("Disconnected from Codex Desktop"))
	}
}
