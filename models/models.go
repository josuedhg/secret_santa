package models

import (
	"time"
)

// EventStatus defines the state of the Secret Santa event
type EventStatus string

const (
	StatusRegistering EventStatus = "registering"
	StatusDrawn       EventStatus = "drawn"
)

// InviteCode represents a single-use invitation code
type InviteCode struct {
	Code          string    `json:"code"`
	RaffleID      string    `json:"raffle_id,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	Used          bool      `json:"used"`
	ParticipantID string    `json:"participant_id,omitempty"`
	AllowReclaim  bool      `json:"allow_reclaim,omitempty"` // Habilita usar el enlace 1 vez más para re-activar sesión en otro navegador
}

// Participant represents a registered person in the Secret Santa
type Participant struct {
	ID           string    `json:"id"`
	RaffleID     string    `json:"raffle_id,omitempty"`
	Name         string    `json:"name"`
	Wishlist     string    `json:"wishlist,omitempty"`
	InviteCode   string    `json:"invite_code"`
	FamilyID     string    `json:"family_id"`               // Grupo familiar / núcleo del hogar
	FamilyName   string    `json:"family_name,omitempty"`    // Nombre de referencia familiar
	IsHead       bool      `json:"is_head"`                  // True si es el titular del enlace de invitación
	SessionToken string    `json:"session_token,omitempty"`  // Token de sesión en navegador del titular
	RegisteredAt time.Time `json:"registered_at"`
	ReceiverID   string    `json:"receiver_id,omitempty"`   // ID de la persona a quien le da regalo
}

// FamilyMemberInput is used when adding family members
type FamilyMemberInput struct {
	Name     string `json:"name"`
	Wishlist string `json:"wishlist,omitempty"`
}

// Event holds the overall Secret Santa event configuration and state
type Event struct {
	ID          string      `json:"id"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Budget      string      `json:"budget,omitempty"`
	Status      EventStatus `json:"status"`
	CreatedAt   time.Time   `json:"created_at"`
	DrawnAt     *time.Time  `json:"drawn_at,omitempty"`
	AdminKey    string      `json:"admin_key"`
}

// AppState represents the complete persisted database
type AppState struct {
	AdminKey     string                 `json:"admin_key,omitempty"`
	Event        Event                  `json:"event,omitempty"`
	Raffles      map[string]Event       `json:"raffles,omitempty"`
	InviteCodes  map[string]InviteCode  `json:"invite_codes"`
	Participants map[string]Participant `json:"participants"`
}
