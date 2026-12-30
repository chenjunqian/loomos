package agentrt

import (
	"time"

	"loomos/internal/pluginapi"
)

// streamSink implements pluginapi.AgentStreamSink on top of a Runtime.
type streamSink struct {
	rt        *Runtime
	sessionID string
	gen       uint64
}

var _ pluginapi.AgentStreamSink = (*streamSink)(nil)

func (s *streamSink) sessionFor(sessionID string) *sessionState {
	if sessionID == "" {
		sessionID = s.sessionID
	}
	st, err := s.rt.getSession(sessionID)
	if err != nil {
		return nil
	}
	return st
}

// activeSessionFor returns the session only if this sink still belongs to the
// session's current adapter generation; late callbacks from closed/replaced
// adapters are ignored.
func (s *streamSink) activeSessionFor(sessionID string) *sessionState {
	st := s.sessionFor(sessionID)
	if st == nil {
		return nil
	}
	st.mu.Lock()
	curGen := st.adapterGen
	st.mu.Unlock()
	if s.gen != 0 && curGen != s.gen {
		return nil
	}
	return st
}

func (s *streamSink) Emit(events []pluginapi.AgentEvent) {
	if len(events) == 0 || !s.rt.beginEmit() {
		return
	}
	defer s.rt.endEmit()
	if s.rt.isClosed() {
		return
	}
	immediateIDs := map[string]bool{}
	var policies []*interactionPolicyCall
	discrete := make([]pluginapi.AgentEvent, 0, len(events))
	for _, ev := range events {
		sid := ev.SessionID
		if sid == "" {
			sid = s.sessionID
			ev.SessionID = sid
		}
		st := s.activeSessionFor(sid)
		if st == nil {
			continue
		}
		immediate, policy := s.rt.applyIncomingEvent(st, ev)
		if immediate {
			immediateIDs[sid] = true
		}
		if policy != nil {
			policies = append(policies, policy)
		}
		if isDiscreteEvent(ev.Type) {
			discrete = append(discrete, ev)
		}
	}
	for _, ev := range discrete {
		s.rt.notifyDiscrete(ev)
	}
	for _, policy := range policies {
		s.rt.scheduleInteractionPolicy(policy)
	}
	if len(immediateIDs) > 0 {
		for sid := range immediateIDs {
			s.rt.flushSession(sid)
		}
		s.rt.persistIndex()
		s.rt.flushActiveMeta()
	}
	for _, ev := range events {
		sid := ev.SessionID
		if sid == "" {
			sid = s.sessionID
		}
		if !immediateIDs[sid] {
			s.rt.markDirty(sid)
		}
	}
}

func (s *streamSink) EmitTextDelta(sessionID, turnID, blockID, role, delta string) {
	if sessionID == "" {
		sessionID = s.sessionID
	}
	if role == "" {
		role = "assistant"
	}
	p := map[string]any{"delta": delta, "role": role}
	if blockID != "" {
		p["block_id"] = blockID
	}
	s.Emit([]pluginapi.AgentEvent{{
		Type:      "text_delta",
		SessionID: sessionID,
		TurnID:    turnID,
		BlockID:   blockID,
		Payload:   p,
	}})
}

func (s *streamSink) EmitThoughtDelta(sessionID, turnID, blockID, delta string) {
	if sessionID == "" {
		sessionID = s.sessionID
	}
	p := map[string]any{"delta": delta}
	if blockID != "" {
		p["block_id"] = blockID
	}
	s.Emit([]pluginapi.AgentEvent{{
		Type:      "thought_delta",
		SessionID: sessionID,
		TurnID:    turnID,
		BlockID:   blockID,
		Payload:   p,
	}})
}

func (s *streamSink) UpdateBackendRef(sessionID string, ref map[string]any) {
	if !s.rt.beginEmit() {
		return
	}
	defer s.rt.endEmit()
	if s.rt.isClosed() {
		return
	}
	if sessionID == "" {
		sessionID = s.sessionID
	}
	st := s.activeSessionFor(sessionID)
	if st == nil {
		return
	}
	st.mu.Lock()
	st.rec.BackendRef = cloneMap(ref)
	st.rec.UpdatedAt = time.Now().UTC()
	st.mu.Unlock()
	s.rt.persistIndex()
	if s.rt.host != nil {
		s.rt.host.Emit("session.updated", map[string]any{"session_id": sessionID, "reason": "backend_ref"})
	}
	s.rt.markDirty(sessionID)
}

func (s *streamSink) UpdateOptions(sessionID string, options []pluginapi.AgentOption) {
	if !s.rt.beginEmit() {
		return
	}
	defer s.rt.endEmit()
	if s.rt.isClosed() {
		return
	}
	if sessionID == "" {
		sessionID = s.sessionID
	}
	st := s.activeSessionFor(sessionID)
	if st == nil {
		return
	}
	st.mu.Lock()
	st.options = append([]pluginapi.AgentOption(nil), options...)
	adapterID := st.adapterID
	if st.rec.Meta == nil {
		st.rec.Meta = map[string]any{}
	}
	persistOptionsMeta(st.rec.Meta, st.options)
	st.rec.UpdatedAt = time.Now().UTC()
	st.mu.Unlock()
	s.rt.cacheAdapterOptions(adapterID, options)
	s.rt.persistIndex()
	s.rt.markDirty(sessionID)
	s.rt.flushActiveMeta()
}
