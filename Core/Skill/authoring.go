package skill

import "context"

// AuthorRequest describes one complete standard Agent Skill. Instructions are
// the Markdown body of SKILL.md; Files contain every supporting portable file.
type AuthorRequest struct {
	ID           ID     `json:"id"`
	Description  string `json:"description"`
	Instructions []byte `json:"instructions"`
	Files        []File `json:"files,omitempty"`
	Provenance   string `json:"provenance,omitempty"`
	AuthorID     string `json:"author_id,omitempty"`
}

type ReviseRequest struct {
	ID               ID     `json:"id"`
	ExpectedRevision uint64 `json:"expected_revision"`
	Description      string `json:"description"`
	Instructions     []byte `json:"instructions"`
	// Files are resource upserts. Omitted resources remain byte-identical.
	Files       []File   `json:"files,omitempty"`
	RemoveFiles []string `json:"remove_files,omitempty"`
	Provenance  string   `json:"provenance,omitempty"`
	AuthorID    string   `json:"author_id,omitempty"`
}

type RetireRequest struct {
	ID               ID     `json:"id"`
	ExpectedRevision uint64 `json:"expected_revision"`
	Reason           string `json:"reason,omitempty"`
	AuthorID         string `json:"author_id,omitempty"`
}

// Manager is the mutable extension of Catalog used by the native Skill
// lifecycle. Implementations must commit complete revisions atomically.
type Manager interface {
	Catalog
	Author(context.Context, AuthorRequest) (Descriptor, error)
	Revise(context.Context, ReviseRequest) (Descriptor, error)
	Retire(context.Context, RetireRequest) (Descriptor, error)
}
