package todo

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// Status represents task status.
type Status string

const (
	StatusPending    Status = "pending"
	StatusInProgress Status = "in_progress"
	StatusCompleted  Status = "completed"
	StatusDeleted    Status = "deleted"
)

// Item represents a todo item.
type Item struct {
	ID         int       `json:"id"`
	Content    string    `json:"content"`
	Status     Status    `json:"status"`
	ActiveForm string    `json:"active_form"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// Repository persists todo snapshots without exposing a storage backend to
// the domain manager.
type Repository interface {
	Load() ([]Item, error)
	Save([]Item) error
}

// Manager handles todo items.
type Manager struct {
	mu         sync.RWMutex
	items      []Item
	nextID     int
	repository Repository
}

// NewManager creates a new todo manager backed by repository. A nil
// repository creates an in-memory manager.
func NewManager(repository Repository) *Manager {
	m := &Manager{items: []Item{}, nextID: 1, repository: repository}
	m.load()
	return m
}

func (m *Manager) load() {
	if m.repository == nil {
		return
	}
	items, err := m.repository.Load()
	if err != nil {
		return
	}
	m.items = cloneItems(items)
	for _, item := range items {
		if item.ID >= m.nextID {
			m.nextID = item.ID + 1
		}
	}
}

func (m *Manager) persist(items []Item) error {
	if m.repository == nil {
		return nil
	}
	return m.repository.Save(cloneItems(items))
}

// Add adds a new todo item.
func (m *Manager) Add(content, activeText string) (*Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	item := Item{
		ID:         m.nextID,
		Content:    content,
		Status:     StatusPending,
		ActiveForm: activeText,
		CreatedAt:  time.Now(),
		UpdatedAt:  time.Now(),
	}

	updated := append(cloneItems(m.items), item)
	if err := m.persist(updated); err != nil {
		return nil, err
	}

	m.items = updated
	m.nextID++
	return &item, nil
}

// Update updates a todo item.
func (m *Manager) Update(id int, status Status) (*Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	updated := cloneItems(m.items)
	for i, item := range updated {
		if item.ID == id {
			updated[i].Status = status
			updated[i].UpdatedAt = time.Now()
			if err := m.persist(updated); err != nil {
				return nil, err
			}
			m.items = updated
			return &updated[i], nil
		}
	}
	return nil, fmt.Errorf("todo not found: %d", id)
}

// Replace atomically replaces the entire todo list.
func (m *Manager) Replace(items []Item) ([]Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	replaced := make([]Item, 0, len(items))
	for i, item := range items {
		createdAt := item.CreatedAt
		if createdAt.IsZero() {
			createdAt = now
		}
		updatedAt := item.UpdatedAt
		if updatedAt.IsZero() {
			updatedAt = now
		}
		replaced = append(replaced, Item{
			ID:         i + 1,
			Content:    item.Content,
			Status:     item.Status,
			ActiveForm: item.ActiveForm,
			CreatedAt:  createdAt,
			UpdatedAt:  updatedAt,
		})
	}

	if err := m.persist(replaced); err != nil {
		return nil, err
	}

	m.items = replaced
	m.nextID = len(replaced) + 1
	return cloneItems(replaced), nil
}

// MaxItems bounds the list size. The tool layer enforces the same ceiling;
// ApplyOps needs it too because appends can push a list past the limit
// without the caller resending every entry.
const MaxItems = 20

// Op is one incremental mutation applied on top of the current list by
// ApplyOps. A nil pointer means "leave this field alone", which is what lets
// one op change only the status of an entry instead of restating its text.
type Op struct {
	// Index is the 1-based position in the current list. 0 appends a new item
	// at the end instead of patching an existing one.
	Index      int
	Content    *string
	Status     *Status
	ActiveForm *string
}

// ApplyOps applies ops atomically: either every op lands or none does, so a
// bad index in the middle of a batch never leaves a half-mutated list. The
// result keeps ID == 1-based position, matching Replace, because the tool
// exposes positions to the model as the handle for the next call.
func (m *Manager) ApplyOps(ops []Op) ([]Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(ops) == 0 {
		return nil, fmt.Errorf("no todo operations given")
	}

	work := cloneItems(m.items)
	now := time.Now()
	for i, op := range ops {
		if op.Index == 0 {
			if op.Content == nil {
				return nil, fmt.Errorf("op %d: append needs content", i)
			}
			content := strings.TrimSpace(*op.Content)
			if content == "" {
				return nil, fmt.Errorf("op %d: content required", i)
			}
			status := StatusPending
			if op.Status != nil {
				status = *op.Status
			}
			activeText := content
			if op.ActiveForm != nil && strings.TrimSpace(*op.ActiveForm) != "" {
				activeText = strings.TrimSpace(*op.ActiveForm)
			}
			work = append(work, Item{
				Content:    content,
				Status:     status,
				ActiveForm: activeText,
				CreatedAt:  now,
				UpdatedAt:  now,
			})
			continue
		}

		if op.Index < 0 || op.Index > len(work) {
			return nil, fmt.Errorf("op %d: index %d out of range 1..%d", i, op.Index, len(work))
		}
		target := &work[op.Index-1]
		if op.Content != nil {
			content := strings.TrimSpace(*op.Content)
			if content == "" {
				return nil, fmt.Errorf("op %d: content required", i)
			}
			target.Content = content
		}
		if op.ActiveForm != nil {
			target.ActiveForm = strings.TrimSpace(*op.ActiveForm)
			if target.ActiveForm == "" {
				target.ActiveForm = target.Content
			}
		}
		if op.Status != nil {
			target.Status = *op.Status
		}
		target.UpdatedAt = now
	}

	// Drop tombstones, then renumber so ID stays equal to the position the
	// model was told about, and so a later full Replace produces the same
	// numbering.
	kept := make([]Item, 0, len(work))
	inProgress := 0
	for _, item := range work {
		switch item.Status {
		case StatusDeleted:
			continue
		case StatusInProgress:
			inProgress++
		case StatusPending, StatusCompleted:
		default:
			return nil, fmt.Errorf("invalid status '%s'", item.Status)
		}
		if strings.TrimSpace(item.Content) == "" {
			return nil, fmt.Errorf("content required")
		}
		kept = append(kept, item)
	}
	if inProgress > 1 {
		return nil, fmt.Errorf("only one in_progress allowed")
	}
	if len(kept) > MaxItems {
		return nil, fmt.Errorf("max %d todos allowed", MaxItems)
	}
	for i := range kept {
		kept[i].ID = i + 1
	}

	if err := m.persist(kept); err != nil {
		return nil, err
	}
	m.items = kept
	m.nextID = len(kept) + 1
	return cloneItems(kept), nil
}

// Reset empties the in-memory todo list, rewinds the next-id counter, and
// persists the empty state to disk so subsequent Add() calls start from id 1.
// Returns any error encountered while writing the empty file so the caller
// can surface a real diagnostic instead of silently believing the list was
// cleared — a silent failure here is exactly what caused stale todos to
// haunt later sessions.
func (m *Manager) Reset() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.persist([]Item{}); err != nil {
		return fmt.Errorf("reset todos: %w", err)
	}
	m.items = []Item{}
	m.nextID = 1
	return nil
}

// List returns all todo items.
func (m *Manager) List() []Item {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneItems(m.items)
}

// Get returns a todo item by ID.
func (m *Manager) Get(id int) (*Item, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, item := range m.items {
		if item.ID == id {
			copy := item
			return &copy, nil
		}
	}
	return nil, fmt.Errorf("todo not found: %d", id)
}

// Delete marks a todo as deleted.
func (m *Manager) Delete(id int) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	updated := cloneItems(m.items)
	for i, item := range updated {
		if item.ID == id {
			updated[i].Status = StatusDeleted
			updated[i].UpdatedAt = time.Now()
			if err := m.persist(updated); err != nil {
				return err
			}
			m.items = updated
			return nil
		}
	}
	return fmt.Errorf("todo not found: %d", id)
}

// Render returns a formatted string representation of todos.
func (m *Manager) Render() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return renderItems(m.items)
}

func renderItems(items []Item) string {
	if len(items) == 0 {
		return "No todos."
	}

	lines := make([]string, 0, len(items)+1)
	done := 0
	for i, item := range items {
		status := "[?]"
		switch item.Status {
		case StatusCompleted:
			status = "[x]"
			done++
		case StatusInProgress:
			status = "[>]"
		case StatusPending:
			status = "[ ]"
		}
		suffix := ""
		if item.Status == StatusInProgress {
			suffix = " <- " + item.ActiveForm
		}

		// 1-based position prefix: it is the index the model passes back to
		// todo_write ops, so the handle must be visible where the list is.
		lines = append(lines, fmt.Sprintf("%d. %s %s%s", i+1, status, item.Content, suffix))
	}
	lines = append(lines, fmt.Sprintf("\n(%d/%d completed)", done, len(items)))
	return strings.Join(lines, "\n")
}

func cloneItems(items []Item) []Item {
	result := make([]Item, len(items))
	copy(result, items)
	return result
}
