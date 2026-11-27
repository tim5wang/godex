package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/sessiongraph"
)

func (s *Service) loadSessionGraph(sessionID string) (*sessiongraph.SessionGraph, error) {
	if err := s.sqliteSessionStoreError(); err != nil {
		return nil, err
	}
	if store, ok := s.sqliteSessionStore().(interface {
		LoadGraph(context.Context, string) (json.RawMessage, bool, error)
	}); ok {
		raw, exists, err := store.LoadGraph(context.Background(), sessionID)
		if err != nil {
			return nil, err
		}
		if exists {
			return s.decodeSessionGraph(sessionID, raw)
		}
	}
	data, _, err := s.readSessionStoreData(context.Background(), sessionID)
	if err != nil {
		return nil, err
	}
	return s.decodeSessionGraph(sessionID, data.Graph)
}

func (s *Service) decodeSessionGraph(sessionID string, raw []byte) (*sessiongraph.SessionGraph, error) {
	if len(raw) > 0 {
		var graph sessiongraph.SessionGraph
		if err := json.Unmarshal(raw, &graph); err != nil {
			graph = sessiongraph.SessionGraph{}
		}
		graph.EnsureMainBranch()
		return &graph, nil
	}
	graph := &sessiongraph.SessionGraph{}
	graph.EnsureMainBranch()
	return graph, nil
}

func (s *Service) writeSessionGraph(session *sessionState) error {
	if session == nil {
		return nil
	}
	session.mu.Lock()
	if session.graph == nil {
		session.graph = &sessiongraph.SessionGraph{}
	}
	session.graph.EnsureMainBranch()
	graph := session.graph.Clone()
	sessionID := session.id
	session.mu.Unlock()
	if err := s.sqliteSessionStoreError(); err != nil {
		return err
	}
	if store, ok := s.sqliteSessionStore().(interface {
		SaveGraph(context.Context, string, json.RawMessage) error
	}); ok {
		data, err := json.MarshalIndent(graph, "", "  ")
		if err != nil {
			return err
		}
		if err := store.SaveGraph(context.Background(), sessionID, data); err == nil {
			return nil
		} else if !strings.Contains(err.Error(), "not found for update") {
			return err
		}
		return s.persistSession(session, s.now())
	}
	return fmt.Errorf("session store does not support graph updates")
}

func sessionGraphNodeID(prefix, id string) sessiongraph.NodeID {
	id = strings.TrimSpace(id)
	if id == "" {
		id = randomSuffix(8)
	}
	return sessiongraph.NodeID("node:" + strings.TrimSpace(prefix) + ":" + id)
}

func (s *Service) appendSessionGraphCheckpoint(session *sessionState, checkpointID, summary string) error {
	if session == nil {
		return nil
	}
	session.mu.Lock()
	if session.graph == nil {
		session.graph = &sessiongraph.SessionGraph{}
	}
	session.graph.EnsureMainBranch()
	nodeID := sessionGraphNodeID("checkpoint", checkpointID)
	if _, err := session.graph.AppendNode(sessiongraph.MainBranchID, nodeID, sessiongraph.CheckpointRecord{
		CheckpointID: strings.TrimSpace(checkpointID),
		Summary:      strings.TrimSpace(summary),
	}); err != nil && !errors.Is(err, sessiongraph.ErrDuplicateID) {
		session.mu.Unlock()
		return err
	}
	session.mu.Unlock()
	return s.writeSessionGraph(session)
}

func (s *Service) cloneSessionGraphBranch(session *sessionState, fromBranch, branchID sessiongraph.BranchID, sourceNode sessiongraph.NodeID) error {
	if session == nil || branchID == "" {
		return nil
	}
	if fromBranch == "" {
		fromBranch = sessiongraph.MainBranchID
	}
	session.mu.Lock()
	if session.graph == nil {
		session.graph = &sessiongraph.SessionGraph{}
	}
	session.graph.EnsureMainBranch()
	if _, ok := session.graph.Head(branchID); !ok {
		if _, err := session.graph.CloneBranch(fromBranch, branchID); err != nil && !errors.Is(err, sessiongraph.ErrBranchExists) {
			session.mu.Unlock()
			return err
		}
	}
	if sourceNode != "" {
		if _, err := session.graph.RollbackBranch(branchID, sourceNode); err != nil && !errors.Is(err, sessiongraph.ErrNotFound) {
			session.mu.Unlock()
			return err
		}
	}
	session.mu.Unlock()
	return s.writeSessionGraph(session)
}

func (s *Service) appendSessionGraphMerge(session *sessionState, job agent.DurableSubagentJobView, summary string) error {
	workerBranch := sessiongraph.BranchID(firstNonEmpty(strings.TrimSpace(job.WorkerBranchID), strings.TrimSpace(job.SourceBranchID)))
	if session == nil || workerBranch == "" {
		return nil
	}
	sourceBranch := sessiongraph.BranchID(firstNonEmpty(strings.TrimSpace(job.SourceBranchID), string(sessiongraph.MainBranchID)))
	sourceNode := sessiongraph.NodeID(strings.TrimSpace(job.SourceNodeID))
	if err := s.cloneSessionGraphBranch(session, sourceBranch, workerBranch, sourceNode); err != nil {
		return err
	}
	session.mu.Lock()
	if session.graph == nil {
		session.graph = &sessiongraph.SessionGraph{}
	}
	session.graph.EnsureMainBranch()
	nodeID := sessionGraphNodeID("merge", firstNonEmpty(job.JobID, randomSuffix(8)))
	if _, err := session.graph.MergeBranch(sessiongraph.MainBranchID, workerBranch, nodeID, sessiongraph.MergeRecord{
		MergeID: strings.TrimSpace(job.JobID),
		Summary: strings.TrimSpace(summary),
	}); err != nil && !errors.Is(err, sessiongraph.ErrDuplicateID) {
		session.mu.Unlock()
		return err
	}
	session.mu.Unlock()
	return s.writeSessionGraph(session)
}
