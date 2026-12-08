package model

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"
)

type UserRole string

const (
	RoleCustomer UserRole = "customer"
	RoleStaff    UserRole = "staff"
	RoleAdmin    UserRole = "admin"
)

func (r UserRole) IsValid() bool {
	switch r {
	case RoleCustomer, RoleStaff, RoleAdmin:
		return true
	default:
		return false
	}
}

type TicketStatus string

const (
	TicketStatusOpen       TicketStatus = "open"
	TicketStatusInProgress TicketStatus = "in_progress"
	TicketStatusResolved   TicketStatus = "resolved"
	TicketStatusClosed     TicketStatus = "closed"
)

func (s TicketStatus) IsValid() bool {
	switch s {
	case TicketStatusOpen, TicketStatusInProgress, TicketStatusResolved, TicketStatusClosed:
		return true
	default:
		return false
	}
}

type TicketPriority string

const (
	PriorityLow    TicketPriority = "low"
	PriorityMedium TicketPriority = "medium"
	PriorityHigh   TicketPriority = "high"
)

func (p TicketPriority) IsValid() bool {
	switch p {
	case PriorityLow, PriorityMedium, PriorityHigh:
		return true
	default:
		return false
	}
}

type TicketCategory string

const (
	CategoryAccount   TicketCategory = "account"
	CategoryBilling   TicketCategory = "billing"
	CategoryTechnical TicketCategory = "technical"
	CategoryOther     TicketCategory = "other"
)

func (c TicketCategory) IsValid() bool {
	switch c {
	case CategoryAccount, CategoryBilling, CategoryTechnical, CategoryOther:
		return true
	default:
		return false
	}
}

type TriageStatus string

const (
	TriagePending    TriageStatus = "pending"
	TriageProcessing TriageStatus = "processing"
	TriageDone       TriageStatus = "done"
	TriageFailed     TriageStatus = "failed"
)

func (s TriageStatus) IsValid() bool {
	switch s {
	case TriagePending, TriageProcessing, TriageDone, TriageFailed:
		return true
	default:
		return false
	}
}

type DraftStatus string

const (
	DraftPendingReview DraftStatus = "pending_review"
	DraftApproved      DraftStatus = "approved"
	DraftRejected      DraftStatus = "rejected"
)

func (s DraftStatus) IsValid() bool {
	switch s {
	case DraftPendingReview, DraftApproved, DraftRejected:
		return true
	default:
		return false
	}
}

// StringSlice stores a JSON array of strings in a PostgreSQL jsonb column.
type StringSlice []string

// Value implements driver.Valuer for database persistence.
func (s StringSlice) Value() (driver.Value, error) {
	if s == nil {
		return "[]", nil
	}
	b, err := json.Marshal([]string(s))
	if err != nil {
		return nil, fmt.Errorf("marshal string slice: %w", err)
	}
	return string(b), nil
}

// Scan implements sql.Scanner for reading jsonb columns.
func (s *StringSlice) Scan(value any) error {
	if value == nil {
		*s = StringSlice{}
		return nil
	}

	var raw []byte
	switch v := value.(type) {
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	default:
		return fmt.Errorf("unsupported type %T for StringSlice", value)
	}

	if len(raw) == 0 {
		*s = StringSlice{}
		return nil
	}

	var parsed []string
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("unmarshal string slice: %w", err)
	}
	*s = StringSlice(parsed)
	return nil
}

type User struct {
	ID           uint      `gorm:"primaryKey"`
	Name         string    `gorm:"size:120;not null"`
	Email        string    `gorm:"size:255;uniqueIndex;not null"`
	PasswordHash string    `gorm:"size:255;not null" json:"-"`
	Role         UserRole  `gorm:"type:varchar(20);not null;default:'customer';index"`
	CreatedAt    time.Time `gorm:"not null;autoCreateTime"`
}

type Ticket struct {
	ID           uint           `gorm:"primaryKey"`
	Subject      string         `gorm:"size:255;not null"`
	Body         string         `gorm:"type:text;not null"`
	Status       TicketStatus   `gorm:"type:varchar(20);not null;default:'open';index"`
	Priority     TicketPriority `gorm:"type:varchar(20);not null;default:'medium';index"`
	Category     TicketCategory `gorm:"type:varchar(20);not null;default:'other';index"`
	CustomerID   uint           `gorm:"not null;index"`
	Customer     User           `gorm:"foreignKey:CustomerID;constraint:OnUpdate:CASCADE,OnDelete:RESTRICT"`
	AssigneeID   *uint          `gorm:"index"`
	Assignee     *User          `gorm:"foreignKey:AssigneeID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
	TriageStatus TriageStatus   `gorm:"type:varchar(20);not null;default:'pending';index"`
	CreatedAt    time.Time      `gorm:"not null;autoCreateTime;index"`
	UpdatedAt    time.Time      `gorm:"not null;autoUpdateTime"`
	FirstReplyAt *time.Time
	ResolvedAt   *time.Time

	Messages []Message `gorm:"foreignKey:TicketID"`
	AIDrafts []AIDraft `gorm:"foreignKey:TicketID"`
}

type Message struct {
	ID        uint      `gorm:"primaryKey"`
	TicketID  uint      `gorm:"not null;index"`
	Ticket    Ticket    `gorm:"foreignKey:TicketID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	AuthorID  uint      `gorm:"not null;index"`
	Author    User      `gorm:"foreignKey:AuthorID;constraint:OnUpdate:CASCADE,OnDelete:RESTRICT"`
	Body      string    `gorm:"type:text;not null"`
	Internal  bool      `gorm:"not null;default:false;index"`
	CreatedAt time.Time `gorm:"not null;autoCreateTime;index"`
}

type KBArticle struct {
	ID        uint      `gorm:"primaryKey"`
	Title     string    `gorm:"size:255;not null"`
	Body      string    `gorm:"type:text;not null"`
	UpdatedAt time.Time `gorm:"not null;autoUpdateTime"`
}

type AIDraft struct {
	ID                uint           `gorm:"primaryKey"`
	TicketID          uint           `gorm:"not null;index"`
	Ticket            Ticket         `gorm:"foreignKey:TicketID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	SuggestedCategory TicketCategory `gorm:"type:varchar(20);not null"`
	SuggestedPriority TicketPriority `gorm:"type:varchar(20);not null"`
	Reply             string         `gorm:"type:text;not null"`
	Summary           string         `gorm:"type:text;not null"`
	Status            DraftStatus    `gorm:"type:varchar(20);not null;default:'pending_review';index"`
	ReviewedBy        *uint          `gorm:"index"`
	Reviewer          *User          `gorm:"foreignKey:ReviewedBy;constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
	Model             string         `gorm:"size:100;not null"`
	Steps             StringSlice    `gorm:"type:jsonb;not null;default:'[]'"`
	CreatedAt         time.Time      `gorm:"not null;autoCreateTime"`
}

// Explicit table names keep GORM aligned with the SQL migrations in /migrations.
// The schema itself is owned by those migrations, not by GORM AutoMigrate.
func (User) TableName() string      { return "users" }
func (Ticket) TableName() string    { return "tickets" }
func (Message) TableName() string   { return "messages" }
func (KBArticle) TableName() string { return "kb_articles" }
func (AIDraft) TableName() string   { return "ai_drafts" }
