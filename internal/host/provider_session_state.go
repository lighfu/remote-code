package host

func (p *nativeProvider) pendingCountLocked(sid string) int {
	count := 0
	for _, q := range p.pending {
		if q.sid == sid {
			count++
		}
	}
	return count
}

func (p *nativeProvider) addPending(id string, q nativePending, entry M) {
	p.mu.Lock()
	defer p.mu.Unlock()
	q.entry = S(p.store.Add(q.sid, entry), "id")
	p.pending[id] = q
	p.publishPendingLocked(q.sid, M{})
}

func (p *nativeProvider) publishPendingLocked(sid string, patch M) {
	p.store.updatePending(sid, p.pendingCountLocked(sid), true, patch)
}

func (p *nativeProvider) applyPendingAnswer(q nativePending, entry, session M) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.store.Patch(q.sid, q.entry, entry)
	p.publishPendingLocked(q.sid, session)
}

func (r *nativeSession) External() string     { r.mu.Lock(); defer r.mu.Unlock(); return r.external }
func (r *nativeSession) SetExternal(v string) { r.mu.Lock(); r.external = v; r.mu.Unlock() }
func (r *nativeSession) Turn() string         { r.mu.Lock(); defer r.mu.Unlock(); return r.turn }
func (r *nativeSession) SetTurn(v string) {
	r.mu.Lock()
	r.turn = v
	r.codexTurnRevision++
	r.mu.Unlock()
}
func (r *nativeSession) Wire() *providerWire     { r.mu.Lock(); defer r.mu.Unlock(); return r.wire }
func (r *nativeSession) SetWire(v *providerWire) { r.mu.Lock(); r.wire = v; r.mu.Unlock() }
func (r *nativeSession) Remote() bool            { r.mu.Lock(); defer r.mu.Unlock(); return r.remote }
func (r *nativeSession) SetRemote(v bool)        { r.mu.Lock(); r.remote = v; r.mu.Unlock() }
func (r *nativeSession) Parent(key string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.parents[key]
}
func (r *nativeSession) SetParent(key, value string) {
	r.mu.Lock()
	if r.parents == nil {
		r.parents = map[string]string{}
	}
	r.parents[key] = value
	r.mu.Unlock()
}
func (r *nativeSession) AppendParent(key, value string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.parents == nil {
		r.parents = map[string]string{}
	}
	r.parents[key] += value
	return r.parents[key]
}
