package storage

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"secret_santa/models"
)

var (
	ErrCodeNotFound           = errors.New("código de invitación no encontrado")
	ErrCodeAlreadyUsed        = errors.New("este código de invitación ya ha sido utilizado")
	ErrRegistrationClosed     = errors.New("el registro está cerrado porque el sorteo ya se realizó")
	ErrNameRequired           = errors.New("el nombre no puede estar vacío")
	ErrNameTaken              = errors.New("este nombre ya ha sido registrado por otro participante en este sorteo")
	ErrParticipantNotFound    = errors.New("participante no encontrado")
	ErrCannotDeleteDrawn      = errors.New("no se pueden eliminar participantes después de realizado el sorteo")
	ErrRaffleNotFound         = errors.New("sorteo no encontrado")
	ErrRaffleTitleRequired    = errors.New("el título del sorteo no puede estar vacío")
	ErrCannotDeleteLastRaffle = errors.New("no se puede eliminar el único sorteo existente")
	ErrCrossRaffleAssignment  = errors.New("asignación inválida entre diferentes sorteos")
)

type Store struct {
	mu       sync.RWMutex
	filePath string
	state    models.AppState
}

// GenerateRandomString generates a secure random string of given length using a URL-safe character set
func GenerateRandomString(n int) string {
	const charset = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // Excludes ambiguous chars like I, O, 0, 1
	result := make([]byte, n)
	for i := 0; i < n; i++ {
		num, err := rand.Int(rand.Reader, big.NewInt(int64(len(charset))))
		if err != nil {
			result[i] = charset[0]
			continue
		}
		result[i] = charset[num.Int64()]
	}
	return string(result)
}

// GenerateID generates a secure hex ID
func GenerateID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewStore initializes or loads the storage
func NewStore(filePath string, defaultAdminKey string) (*Store, error) {
	defaultEvent := models.Event{
		ID:          GenerateID(),
		Title:       "Intercambio de Regalos 🎁",
		Description: "¡Bienvenidos a nuestro intercambio navideño!",
		Budget:      "$25 - $30",
		Status:      models.StatusRegistering,
		CreatedAt:   time.Now(),
		AdminKey:    defaultAdminKey,
	}

	s := &Store{
		filePath: filePath,
		state: models.AppState{
			AdminKey: defaultAdminKey,
			Event:    defaultEvent,
			Raffles: map[string]models.Event{
				defaultEvent.ID: defaultEvent,
			},
			InviteCodes:  make(map[string]models.InviteCode),
			Participants: make(map[string]models.Participant),
		},
	}

	if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
		return nil, fmt.Errorf("error al crear el directorio de datos: %w", err)
	}

	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		if s.state.AdminKey == "" {
			s.state.AdminKey = GenerateRandomString(12)
		}
		defaultEvent.AdminKey = s.state.AdminKey
		s.state.Event = defaultEvent
		s.state.Raffles[defaultEvent.ID] = defaultEvent
		if err := s.saveLocked(); err != nil {
			return nil, fmt.Errorf("error al inicializar el almacenamiento: %w", err)
		}
	} else {
		data, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("error al leer el archivo de datos: %w", err)
		}
		var loaded models.AppState
		if err := json.Unmarshal(data, &loaded); err != nil {
			return nil, fmt.Errorf("error al deserializar el estado: %w", err)
		}
		s.state = loaded

		dirty := false
		if s.state.InviteCodes == nil {
			s.state.InviteCodes = make(map[string]models.InviteCode)
		}
		if s.state.Participants == nil {
			s.state.Participants = make(map[string]models.Participant)
		}
		if s.state.Raffles == nil {
			s.state.Raffles = make(map[string]models.Event)
		}

		// Migrate legacy AdminKey
		if s.state.AdminKey == "" {
			if s.state.Event.AdminKey != "" {
				s.state.AdminKey = s.state.Event.AdminKey
			} else if defaultAdminKey != "" {
				s.state.AdminKey = defaultAdminKey
			} else {
				s.state.AdminKey = GenerateRandomString(12)
			}
			dirty = true
		}
		if defaultAdminKey != "" && s.state.AdminKey != defaultAdminKey {
			s.state.AdminKey = defaultAdminKey
			dirty = true
		}

		// Migrate legacy single Event into Raffles map
		if len(s.state.Raffles) == 0 {
			legacy := s.state.Event
			if legacy.ID == "" {
				legacy.ID = GenerateID()
				legacy.Title = "Intercambio de Regalos 🎁"
				legacy.Description = "¡Bienvenidos a nuestro intercambio navideño!"
				legacy.Budget = "$25 - $30"
				legacy.Status = models.StatusRegistering
				legacy.CreatedAt = time.Now()
			}
			legacy.AdminKey = s.state.AdminKey
			s.state.Raffles[legacy.ID] = legacy
			s.state.Event = legacy
			dirty = true
		}

		// Backfill RaffleID on legacy invite codes and participants
		defID := s.defaultRaffleIDLocked()
		for code, inv := range s.state.InviteCodes {
			if inv.RaffleID == "" {
				inv.RaffleID = defID
				s.state.InviteCodes[code] = inv
				dirty = true
			}
		}
		for id, p := range s.state.Participants {
			if p.RaffleID == "" {
				p.RaffleID = defID
				s.state.Participants[id] = p
				dirty = true
			}
		}

		s.syncLegacyEventLocked()
		if dirty {
			_ = s.saveLocked()
		}
	}

	return s, nil
}

func (s *Store) defaultRaffleIDLocked() string {
	if s.state.Event.ID != "" {
		if _, ok := s.state.Raffles[s.state.Event.ID]; ok {
			return s.state.Event.ID
		}
	}
	raffles := s.listRafflesLocked()
	if len(raffles) == 0 {
		return ""
	}
	return raffles[0].ID
}

func (s *Store) listRafflesLocked() []models.Event {
	raffles := make([]models.Event, 0, len(s.state.Raffles))
	for _, r := range s.state.Raffles {
		r.AdminKey = s.state.AdminKey
		raffles = append(raffles, r)
	}
	sort.Slice(raffles, func(i, j int) bool {
		if !raffles[i].CreatedAt.Equal(raffles[j].CreatedAt) {
			return raffles[i].CreatedAt.Before(raffles[j].CreatedAt)
		}
		return raffles[i].ID < raffles[j].ID
	})
	return raffles
}

func (s *Store) syncLegacyEventLocked() {
	defID := s.defaultRaffleIDLocked()
	if defID != "" {
		ev := s.state.Raffles[defID]
		ev.AdminKey = s.state.AdminKey
		s.state.Event = ev
	} else {
		s.state.Event = models.Event{AdminKey: s.state.AdminKey}
	}
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return fmt.Errorf("error al formatear estado: %w", err)
	}

	tmpFile := s.filePath + ".tmp"
	if err := os.WriteFile(tmpFile, data, 0600); err != nil {
		return fmt.Errorf("error al escribir archivo temporal: %w", err)
	}

	if err := os.Rename(tmpFile, s.filePath); err != nil {
		return fmt.Errorf("error al confirmar archivo de estado: %w", err)
	}

	return nil
}

// GetAdminKey returns the shared organizer admin key
func (s *Store) GetAdminKey() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.AdminKey
}

// GetEvent returns a copy of the default event/raffle details
func (s *Store) GetEvent() models.Event {
	return s.GetDefaultRaffle()
}

// GetDefaultRaffle returns the oldest/default raffle
func (s *Store) GetDefaultRaffle() models.Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	defID := s.defaultRaffleIDLocked()
	if defID == "" {
		return models.Event{AdminKey: s.state.AdminKey}
	}
	ev := s.state.Raffles[defID]
	ev.AdminKey = s.state.AdminKey
	return ev
}

// ListRaffles returns all raffles sorted by creation time
func (s *Store) ListRaffles() []models.Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.listRafflesLocked()
}

// GetRaffle looks up a raffle by its ID
func (s *Store) GetRaffle(raffleID string) (models.Event, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.state.Raffles[raffleID]
	if ok {
		r.AdminKey = s.state.AdminKey
	}
	return r, ok
}

// CreateRaffle creates a new independent raffle managed by the same admin
func (s *Store) CreateRaffle(title, description, budget string) (*models.Event, error) {
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		return nil, ErrRaffleTitleRequired
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	raffle := models.Event{
		ID:          GenerateID(),
		Title:       cleanTitle,
		Description: strings.TrimSpace(description),
		Budget:      strings.TrimSpace(budget),
		Status:      models.StatusRegistering,
		CreatedAt:   time.Now(),
		AdminKey:    s.state.AdminKey,
	}

	s.state.Raffles[raffle.ID] = raffle
	s.syncLegacyEventLocked()

	if err := s.saveLocked(); err != nil {
		return nil, err
	}

	return &raffle, nil
}

// UpdateEvent updates editable properties on the default raffle
func (s *Store) UpdateEvent(title, description, budget string) error {
	s.mu.Lock()
	defID := s.defaultRaffleIDLocked()
	s.mu.Unlock()
	return s.UpdateRaffle(defID, title, description, budget)
}

// UpdateRaffle updates editable properties on a specific raffle
func (s *Store) UpdateRaffle(raffleID, title, description, budget string) error {
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		return ErrRaffleTitleRequired
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	raffle, ok := s.state.Raffles[raffleID]
	if !ok {
		return ErrRaffleNotFound
	}

	raffle.Title = cleanTitle
	raffle.Description = strings.TrimSpace(description)
	raffle.Budget = strings.TrimSpace(budget)
	raffle.AdminKey = s.state.AdminKey

	s.state.Raffles[raffleID] = raffle
	s.syncLegacyEventLocked()

	return s.saveLocked()
}

// DeleteRaffle deletes a raffle along with all of its invite codes and participants
func (s *Store) DeleteRaffle(raffleID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.state.Raffles[raffleID]; !ok {
		return ErrRaffleNotFound
	}
	if len(s.state.Raffles) <= 1 {
		return ErrCannotDeleteLastRaffle
	}

	delete(s.state.Raffles, raffleID)
	for code, inv := range s.state.InviteCodes {
		if inv.RaffleID == raffleID {
			delete(s.state.InviteCodes, code)
		}
	}
	for id, p := range s.state.Participants {
		if p.RaffleID == raffleID {
			delete(s.state.Participants, id)
		}
	}

	s.syncLegacyEventLocked()
	return s.saveLocked()
}

// GenerateInviteCodes creates n unique invite codes for the default raffle
func (s *Store) GenerateInviteCodes(count int) ([]models.InviteCode, error) {
	s.mu.RLock()
	defID := s.defaultRaffleIDLocked()
	s.mu.RUnlock()
	return s.GenerateInviteCodesForRaffle(defID, count)
}

// GenerateInviteCodesForRaffle creates n unique invite codes scoped to a specific raffle
func (s *Store) GenerateInviteCodesForRaffle(raffleID string, count int) ([]models.InviteCode, error) {
	if count <= 0 {
		return nil, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.state.Raffles[raffleID]; !ok {
		return nil, ErrRaffleNotFound
	}

	newCodes := make([]models.InviteCode, 0, count)
	for i := 0; i < count; i++ {
		var code string
		for {
			code = "REGALO-" + GenerateRandomString(4) + "-" + GenerateRandomString(4)
			if _, exists := s.state.InviteCodes[code]; !exists {
				break
			}
		}

		inv := models.InviteCode{
			Code:      code,
			RaffleID:  raffleID,
			CreatedAt: time.Now(),
			Used:      false,
		}
		s.state.InviteCodes[code] = inv
		newCodes = append(newCodes, inv)
	}

	if err := s.saveLocked(); err != nil {
		return nil, err
	}

	return newCodes, nil
}

// GetInviteCode looks up an invite code
func (s *Store) GetInviteCode(code string) (models.InviteCode, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	inv, exists := s.state.InviteCodes[strings.ToUpper(strings.TrimSpace(code))]
	return inv, exists
}

// ListInviteCodes returns all invite codes
func (s *Store) ListInviteCodes() []models.InviteCode {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]models.InviteCode, 0, len(s.state.InviteCodes))
	for _, c := range s.state.InviteCodes {
		result = append(result, c)
	}
	return result
}

// ListInviteCodesByRaffle returns all invite codes belonging to a specific raffle
func (s *Store) ListInviteCodesByRaffle(raffleID string) []models.InviteCode {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]models.InviteCode, 0)
	for _, c := range s.state.InviteCodes {
		if c.RaffleID == raffleID {
			result = append(result, c)
		}
	}
	return result
}

// RegisterParticipant claims an invite code and registers a new titular participant
func (s *Store) RegisterParticipant(code, name, wishlist string) (*models.Participant, error) {
	cleanCode := strings.ToUpper(strings.TrimSpace(code))
	cleanName := strings.TrimSpace(name)
	cleanWishlist := strings.TrimSpace(wishlist)

	if cleanName == "" {
		return nil, ErrNameRequired
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	inv, exists := s.state.InviteCodes[cleanCode]
	if !exists {
		return nil, ErrCodeNotFound
	}
	if inv.Used {
		return nil, ErrCodeAlreadyUsed
	}

	raffle, ok := s.state.Raffles[inv.RaffleID]
	if !ok {
		return nil, ErrRaffleNotFound
	}
	if raffle.Status == models.StatusDrawn {
		return nil, ErrRegistrationClosed
	}

	// Regla: No se permiten nombres duplicados dentro del mismo sorteo (comparación insensible a mayúsculas)
	for _, p := range s.state.Participants {
		if p.RaffleID == inv.RaffleID && strings.EqualFold(p.Name, cleanName) {
			return nil, fmt.Errorf("%w: '%s'", ErrNameTaken, cleanName)
		}
	}

	pID := GenerateID()
	sessionToken := GenerateID() + GenerateID()

	participant := models.Participant{
		ID:           pID,
		RaffleID:     inv.RaffleID,
		Name:         cleanName,
		Wishlist:     cleanWishlist,
		InviteCode:   cleanCode,
		FamilyID:     pID,
		FamilyName:   cleanName,
		IsHead:       true,
		SessionToken: sessionToken,
		RegisteredAt: time.Now(),
	}

	inv.Used = true
	inv.ParticipantID = pID
	s.state.InviteCodes[cleanCode] = inv
	s.state.Participants[pID] = participant

	if err := s.saveLocked(); err != nil {
		return nil, err
	}

	return &participant, nil
}

// AddFamilyMember registers an additional participant under the same family group and invite code
func (s *Store) AddFamilyMember(headID, name, wishlist string) (*models.Participant, error) {
	cleanName := strings.TrimSpace(name)
	cleanWishlist := strings.TrimSpace(wishlist)

	if cleanName == "" {
		return nil, ErrNameRequired
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	head, exists := s.state.Participants[headID]
	if !exists {
		return nil, ErrParticipantNotFound
	}

	raffle, ok := s.state.Raffles[head.RaffleID]
	if !ok {
		return nil, ErrRaffleNotFound
	}
	if raffle.Status == models.StatusDrawn {
		return nil, ErrRegistrationClosed
	}

	// Regla: No se permiten nombres duplicados en el mismo sorteo
	for _, p := range s.state.Participants {
		if p.RaffleID == head.RaffleID && strings.EqualFold(p.Name, cleanName) {
			return nil, fmt.Errorf("%w: '%s'", ErrNameTaken, cleanName)
		}
	}

	mID := GenerateID()
	familyID := head.FamilyID
	if familyID == "" {
		familyID = head.ID
	}
	familyName := head.FamilyName
	if familyName == "" {
		familyName = head.Name
	}

	member := models.Participant{
		ID:           mID,
		RaffleID:     head.RaffleID,
		Name:         cleanName,
		Wishlist:     cleanWishlist,
		InviteCode:   head.InviteCode,
		FamilyID:     familyID,
		FamilyName:   familyName,
		IsHead:       false,
		SessionToken: head.SessionToken,
		RegisteredAt: time.Now(),
	}

	s.state.Participants[mID] = member

	if err := s.saveLocked(); err != nil {
		return nil, err
	}

	return &member, nil
}

// GetFamilyMembers returns all participants belonging to a specific family ID
func (s *Store) GetFamilyMembers(familyID string) []models.Participant {
	if familyID == "" {
		return nil
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var members []models.Participant
	for _, p := range s.state.Participants {
		pFamily := p.FamilyID
		if pFamily == "" {
			pFamily = p.ID
		}
		if pFamily == familyID {
			members = append(members, p)
		}
	}

	sort.Slice(members, func(i, j int) bool {
		if members[i].IsHead != members[j].IsHead {
			return members[i].IsHead // Head first
		}
		return members[i].RegisteredAt.Before(members[j].RegisteredAt)
	})

	return members
}

// DeleteFamilyMember removes a non-head family member before the draw
func (s *Store) DeleteFamilyMember(headID, memberID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	head, exists := s.state.Participants[headID]
	if !exists {
		return ErrParticipantNotFound
	}

	raffle, ok := s.state.Raffles[head.RaffleID]
	if !ok {
		return ErrRaffleNotFound
	}
	if raffle.Status == models.StatusDrawn {
		return ErrCannotDeleteDrawn
	}

	member, exists := s.state.Participants[memberID]
	if !exists {
		return ErrParticipantNotFound
	}

	if head.RaffleID != member.RaffleID {
		return errors.New("no autorizado para eliminar este participante")
	}

	headFam := head.FamilyID
	if headFam == "" {
		headFam = head.ID
	}
	memberFam := member.FamilyID
	if memberFam == "" {
		memberFam = member.ID
	}

	if headFam != memberFam || member.IsHead {
		return errors.New("no autorizado para eliminar este participante")
	}

	delete(s.state.Participants, memberID)
	return s.saveLocked()
}

// GetParticipant looks up a participant by ID
func (s *Store) GetParticipant(id string) (models.Participant, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	p, exists := s.state.Participants[id]
	return p, exists
}

// GetParticipantByCode finds the titular participant who redeemed this code
func (s *Store) GetParticipantByCode(code string) (models.Participant, bool) {
	cleanCode := strings.ToUpper(strings.TrimSpace(code))
	s.mu.RLock()
	defer s.mu.RUnlock()

	var fallback models.Participant
	foundFallback := false

	for _, p := range s.state.Participants {
		if p.InviteCode == cleanCode {
			if p.IsHead {
				return p, true
			}
			if !foundFallback {
				fallback = p
				foundFallback = true
			}
		}
	}
	return fallback, foundFallback
}

// GetParticipantBySession finds the primary participant associated with a session cookie
func (s *Store) GetParticipantBySession(sessionToken string) (models.Participant, bool) {
	if sessionToken == "" {
		return models.Participant{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	var fallback models.Participant
	foundFallback := false

	for _, p := range s.state.Participants {
		if p.SessionToken == sessionToken {
			if p.IsHead {
				return p, true
			}
			if !foundFallback {
				fallback = p
				foundFallback = true
			}
		}
	}
	return fallback, foundFallback
}

// ListParticipants returns all registered participants
func (s *Store) ListParticipants() []models.Participant {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]models.Participant, 0, len(s.state.Participants))
	for _, p := range s.state.Participants {
		result = append(result, p)
	}
	return result
}

// ListParticipantsByRaffle returns all registered participants for a specific raffle
func (s *Store) ListParticipantsByRaffle(raffleID string) []models.Participant {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]models.Participant, 0)
	for _, p := range s.state.Participants {
		if p.RaffleID == raffleID {
			result = append(result, p)
		}
	}
	return result
}

// DeleteParticipant removes a participant before the draw.
// If the participant is the head of a family, it deletes all family members and frees up their invite code.
// If the participant is an extra family member, only that member is removed.
func (s *Store) DeleteParticipant(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	p, exists := s.state.Participants[id]
	if !exists {
		return ErrParticipantNotFound
	}

	raffle, ok := s.state.Raffles[p.RaffleID]
	if !ok {
		return ErrRaffleNotFound
	}
	if raffle.Status == models.StatusDrawn {
		return ErrCannotDeleteDrawn
	}

	// Si es el titular (o el único con ese código):
	if p.IsHead || p.FamilyID == "" || p.FamilyID == p.ID {
		familyID := p.FamilyID
		if familyID == "" {
			familyID = p.ID
		}

		// Eliminar todos los miembros de este núcleo familiar dentro del mismo sorteo
		for otherID, otherP := range s.state.Participants {
			otherFam := otherP.FamilyID
			if otherFam == "" {
				otherFam = otherP.ID
			}
			if otherP.RaffleID == p.RaffleID && otherFam == familyID {
				delete(s.state.Participants, otherID)
			}
		}

		// Liberar el código de invitación
		if inv, ok := s.state.InviteCodes[p.InviteCode]; ok {
			inv.Used = false
			inv.ParticipantID = ""
			s.state.InviteCodes[p.InviteCode] = inv
		}
	} else {
		// Solo es un familiar adicional: eliminarlo individualmente
		delete(s.state.Participants, id)
	}

	return s.saveLocked()
}

// SaveDrawResults commits the draw assignments for the default raffle
func (s *Store) SaveDrawResults(assignments map[string]string) error {
	s.mu.RLock()
	defID := s.defaultRaffleIDLocked()
	s.mu.RUnlock()
	return s.SaveDrawResultsForRaffle(defID, assignments)
}

// SaveDrawResultsForRaffle commits draw assignments scoped strictly to a single raffle
func (s *Store) SaveDrawResultsForRaffle(raffleID string, assignments map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	raffle, ok := s.state.Raffles[raffleID]
	if !ok {
		return ErrRaffleNotFound
	}
	if raffle.Status == models.StatusDrawn {
		return ErrRegistrationClosed
	}

	// Validar que todos los participantes pertenezcan estrictamente a este sorteo
	for giverID, receiverID := range assignments {
		giver, okG := s.state.Participants[giverID]
		receiver, okR := s.state.Participants[receiverID]
		if !okG || !okR || giver.RaffleID != raffleID || receiver.RaffleID != raffleID {
			return ErrCrossRaffleAssignment
		}
		if giverID == receiverID {
			return fmt.Errorf("autoasignación detectada para %s", giver.Name)
		}
	}

	now := time.Now()
	raffle.Status = models.StatusDrawn
	raffle.DrawnAt = &now
	raffle.AdminKey = s.state.AdminKey
	s.state.Raffles[raffleID] = raffle

	for giverID, receiverID := range assignments {
		p := s.state.Participants[giverID]
		p.ReceiverID = receiverID
		s.state.Participants[giverID] = p
	}

	s.syncLegacyEventLocked()
	return s.saveLocked()
}

// ResetDraw allows resetting the draw for the default raffle
func (s *Store) ResetDraw() error {
	s.mu.RLock()
	defID := s.defaultRaffleIDLocked()
	s.mu.RUnlock()
	return s.ResetDrawForRaffle(defID)
}

// ResetDrawForRaffle resets a specific raffle back to registering state
func (s *Store) ResetDrawForRaffle(raffleID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	raffle, ok := s.state.Raffles[raffleID]
	if !ok {
		return ErrRaffleNotFound
	}

	raffle.Status = models.StatusRegistering
	raffle.DrawnAt = nil
	raffle.AdminKey = s.state.AdminKey
	s.state.Raffles[raffleID] = raffle

	for id, p := range s.state.Participants {
		if p.RaffleID == raffleID {
			p.ReceiverID = ""
			s.state.Participants[id] = p
		}
	}

	s.syncLegacyEventLocked()
	return s.saveLocked()
}

// UnlockInviteCode enables an already used invite code to be claimed once more on a new device
func (s *Store) UnlockInviteCode(code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	cleanCode := strings.ToUpper(strings.TrimSpace(code))
	inv, exists := s.state.InviteCodes[cleanCode]
	if !exists {
		return ErrCodeNotFound
	}
	if !inv.Used {
		return errors.New("el código aún no ha sido utilizado")
	}

	inv.AllowReclaim = true
	s.state.InviteCodes[cleanCode] = inv
	return s.saveLocked()
}

// LockInviteCode cancels an unlock request for an invite code
func (s *Store) LockInviteCode(code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	cleanCode := strings.ToUpper(strings.TrimSpace(code))
	inv, exists := s.state.InviteCodes[cleanCode]
	if !exists {
		return ErrCodeNotFound
	}

	inv.AllowReclaim = false
	s.state.InviteCodes[cleanCode] = inv
	return s.saveLocked()
}

// ClaimReclaim consumes an unlocked code, generates a fresh session token, and re-locks the code
func (s *Store) ClaimReclaim(code string) (*models.Participant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cleanCode := strings.ToUpper(strings.TrimSpace(code))
	inv, exists := s.state.InviteCodes[cleanCode]
	if !exists {
		return nil, ErrCodeNotFound
	}
	if !inv.Used || !inv.AllowReclaim {
		return nil, errors.New("este código no está habilitado para un nuevo dispositivo")
	}

	var head models.Participant
	found := false
	if inv.ParticipantID != "" {
		if p, ok := s.state.Participants[inv.ParticipantID]; ok {
			head = p
			found = true
		}
	}
	if !found {
		for _, p := range s.state.Participants {
			if p.InviteCode == cleanCode {
				head = p
				found = true
				if p.IsHead {
					break
				}
			}
		}
	}
	if !found {
		return nil, ErrParticipantNotFound
	}

	// Generar nuevo token de sesión único para el nuevo navegador
	newToken := GenerateID() + GenerateID()
	head.SessionToken = newToken
	s.state.Participants[head.ID] = head

	// Actualizar a los miembros familiares del mismo grupo y sorteo para mantener consistencia
	for id, m := range s.state.Participants {
		if m.RaffleID == head.RaffleID && m.FamilyID == head.FamilyID && m.ID != head.ID {
			m.SessionToken = newToken
			s.state.Participants[id] = m
		}
	}

	// Consumir el desbloqueo (vuelve a quedar bloqueado para otros)
	inv.AllowReclaim = false
	s.state.InviteCodes[cleanCode] = inv

	if err := s.saveLocked(); err != nil {
		return nil, err
	}

	return &head, nil
}

