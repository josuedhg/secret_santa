package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"secret_santa/models"
)

func TestStoreFlow(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "intercambio_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	dbPath := filepath.Join(tmpDir, "test.json")
	store, err := NewStore(dbPath, "test-admin-key")
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}

	// 1. Generate invite codes
	codes, err := store.GenerateInviteCodes(3)
	if err != nil {
		t.Fatalf("failed to generate codes: %v", err)
	}
	if len(codes) != 3 {
		t.Fatalf("expected 3 codes, got %d", len(codes))
	}

	code1 := codes[0].Code
	code2 := codes[1].Code
	code3 := codes[2].Code

	// 2. Register participant with code1
	p1, err := store.RegisterParticipant(code1, "Alicia Gómez", "Libros")
	if err != nil {
		t.Fatalf("failed to register p1: %v", err)
	}
	if p1.Name != "Alicia Gómez" {
		t.Fatalf("expected Alicia Gómez, got %s", p1.Name)
	}
	if p1.SessionToken == "" {
		t.Fatal("expected non-empty SessionToken")
	}
	if !p1.IsHead {
		t.Fatal("expected IsHead=true for titular")
	}

	// Verify session lookup
	bySession, ok := store.GetParticipantBySession(p1.SessionToken)
	if !ok || bySession.ID != p1.ID {
		t.Fatalf("failed to get participant by session token")
	}

	// 3. Try registering again with the same code (must fail)
	_, err = store.RegisterParticipant(code1, "Roberto", "")
	if err != ErrCodeAlreadyUsed {
		t.Fatalf("expected ErrCodeAlreadyUsed, got: %v", err)
	}

	// 4. Try registering with a duplicate name (case-insensitive check)
	_, err = store.RegisterParticipant(code2, "alicia gómez", "")
	if err == nil || !strings.Contains(err.Error(), "ya ha sido registrado") {
		t.Fatalf("expected duplicate name error, got: %v", err)
	}

	// 5. Register Bob and Charlie
	p2, err := store.RegisterParticipant(code2, "Roberto Martínez", "Chocolates")
	if err != nil {
		t.Fatalf("failed to register p2: %v", err)
	}

	p3, err := store.RegisterParticipant(code3, "Carlos Sánchez", "Café de grano")
	if err != nil {
		t.Fatalf("failed to register p3: %v", err)
	}

	// 6. Look up participant by code
	found, ok := store.GetParticipantByCode(code1)
	if !ok || found.ID != p1.ID {
		t.Fatalf("failed to find participant by code %s", code1)
	}

	// 7. Verify all participants listed
	participants := store.ListParticipants()
	if len(participants) != 3 {
		t.Fatalf("expected 3 participants, got %d", len(participants))
	}

	// 8. Save draw results
	assignments := map[string]string{
		p1.ID: p2.ID,
		p2.ID: p3.ID,
		p3.ID: p1.ID,
	}
	if err := store.SaveDrawResults(assignments); err != nil {
		t.Fatalf("failed to save draw results: %v", err)
	}

	// 9. Verify persistence across store re-instantiation
	store2, err := NewStore(dbPath, "test-admin-key")
	if err != nil {
		t.Fatalf("failed to reload store: %v", err)
	}

	reloadedP1, ok := store2.GetParticipant(p1.ID)
	if !ok {
		t.Fatal("p1 not found after reload")
	}
	if reloadedP1.ReceiverID != p2.ID {
		t.Fatalf("expected receiver %s, got %s", p2.ID, reloadedP1.ReceiverID)
	}
}

func TestStore_FamilyMembers(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "intercambio_fam_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	dbPath := filepath.Join(tmpDir, "test_fam.json")
	store, err := NewStore(dbPath, "test-admin-key")
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}

	codes, _ := store.GenerateInviteCodes(2)
	head, err := store.RegisterParticipant(codes[0].Code, "Mamá Laura", "Plantas")
	if err != nil {
		t.Fatalf("failed to register head: %v", err)
	}

	// Add child 1
	kid1, err := store.AddFamilyMember(head.ID, "Lucas (Hijo)", "Lego Star Wars")
	if err != nil {
		t.Fatalf("failed to add kid1: %v", err)
	}
	if kid1.FamilyID != head.FamilyID {
		t.Fatalf("expected same FamilyID %s, got %s", head.FamilyID, kid1.FamilyID)
	}
	if kid1.IsHead {
		t.Fatal("expected IsHead=false for family member")
	}

	// Add child 2
	kid2, err := store.AddFamilyMember(head.ID, "Sofía (Hija)", "Pinturas al óleo")
	if err != nil {
		t.Fatalf("failed to add kid2: %v", err)
	}

	// Duplicate name check for family member
	_, err = store.AddFamilyMember(head.ID, "lucas (hijo)", "")
	if err == nil {
		t.Fatal("expected error for duplicate family member name")
	}

	// Get family members
	fam := store.GetFamilyMembers(head.FamilyID)
	if len(fam) != 3 {
		t.Fatalf("expected 3 family members, got %d", len(fam))
	}
	if fam[0].ID != head.ID {
		t.Fatalf("expected head to be first, got %s", fam[0].Name)
	}

	// Delete one child
	err = store.DeleteFamilyMember(head.ID, kid2.ID)
	if err != nil {
		t.Fatalf("failed to delete kid2: %v", err)
	}

	famAfterDel := store.GetFamilyMembers(head.FamilyID)
	if len(famAfterDel) != 2 {
		t.Fatalf("expected 2 family members after delete, got %d", len(famAfterDel))
	}

	// Delete head: should delete entire family and free invite code
	err = store.DeleteParticipant(head.ID)
	if err != nil {
		t.Fatalf("failed to delete head: %v", err)
	}

	allP := store.ListParticipants()
	if len(allP) != 0 {
		t.Fatalf("expected 0 participants after deleting head, got %d", len(allP))
	}

	inv, _ := store.GetInviteCode(codes[0].Code)
	if inv.Used {
		t.Fatal("expected invite code to be freed (Used=false)")
	}
}

func TestStore_MultipleRafflesIsolationAndMigration(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "intercambio_multi_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	dbPath := filepath.Join(tmpDir, "multi.json")
	store, err := NewStore(dbPath, "shared-admin-key")
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}

	r1 := store.GetDefaultRaffle()
	r2, err := store.CreateRaffle("Oficina", "Intercambio del trabajo", "$500")
	if err != nil {
		t.Fatalf("failed to create second raffle: %v", err)
	}

	if store.GetAdminKey() != "shared-admin-key" || r1.AdminKey != "shared-admin-key" || r2.AdminKey != "shared-admin-key" {
		t.Fatal("expected both raffles to share the same admin key")
	}

	codesR1, _ := store.GenerateInviteCodesForRaffle(r1.ID, 2)
	codesR2, _ := store.GenerateInviteCodesForRaffle(r2.ID, 2)

	// Same name allowed in different raffles
	p1A, err := store.RegisterParticipant(codesR1[0].Code, "Ana", "Libro")
	if err != nil {
		t.Fatalf("failed to register Ana in r1: %v", err)
	}
	p2A, err := store.RegisterParticipant(codesR2[0].Code, "Ana", "Taza")
	if err != nil {
		t.Fatalf("expected same name Ana allowed in r2, got: %v", err)
	}

	p1B, err := store.RegisterParticipant(codesR1[1].Code, "Luis", "Café")
	if err != nil {
		t.Fatalf("failed to register Luis in r1: %v", err)
	}
	p2B, err := store.RegisterParticipant(codesR2[1].Code, "Sofía", "Chocolate")
	if err != nil {
		t.Fatalf("failed to register Sofía in r2: %v", err)
	}

	// Cross-raffle draw save must be rejected
	err = store.SaveDrawResultsForRaffle(r1.ID, map[string]string{
		p1A.ID: p2A.ID,
		p2A.ID: p1A.ID,
	})
	if !errors.Is(err, ErrCrossRaffleAssignment) {
		t.Fatalf("expected ErrCrossRaffleAssignment, got: %v", err)
	}

	// Valid draw in r1 should NOT close r2
	if err := store.SaveDrawResultsForRaffle(r1.ID, map[string]string{
		p1A.ID: p1B.ID,
		p1B.ID: p1A.ID,
	}); err != nil {
		t.Fatalf("failed to save draw for r1: %v", err)
	}

	r1Reloaded, _ := store.GetRaffle(r1.ID)
	r2Reloaded, _ := store.GetRaffle(r2.ID)
	if r1Reloaded.Status != models.StatusDrawn {
		t.Fatal("expected r1 to be drawn")
	}
	if r2Reloaded.Status != models.StatusRegistering {
		t.Fatal("expected r2 to stay open for registration")
	}

	// Resetting r2 must not affect r1
	if err := store.SaveDrawResultsForRaffle(r2.ID, map[string]string{
		p2A.ID: p2B.ID,
		p2B.ID: p2A.ID,
	}); err != nil {
		t.Fatalf("failed to save draw for r2: %v", err)
	}
	if err := store.ResetDrawForRaffle(r2.ID); err != nil {
		t.Fatalf("failed to reset r2: %v", err)
	}
	p1AAfter, _ := store.GetParticipant(p1A.ID)
	if p1AAfter.ReceiverID != p1B.ID {
		t.Fatal("resetting r2 should not clear r1 assignments")
	}

	// Deleting r2 removes only r2 participants and codes
	if err := store.DeleteRaffle(r2.ID); err != nil {
		t.Fatalf("failed to delete r2: %v", err)
	}
	if len(store.ListParticipantsByRaffle(r2.ID)) != 0 || len(store.ListInviteCodesByRaffle(r2.ID)) != 0 {
		t.Fatal("expected r2 participants and codes to be deleted")
	}
	if len(store.ListParticipantsByRaffle(r1.ID)) != 2 {
		t.Fatal("expected r1 participants to remain untouched")
	}
	if err := store.DeleteRaffle(r1.ID); !errors.Is(err, ErrCannotDeleteLastRaffle) {
		t.Fatalf("expected ErrCannotDeleteLastRaffle, got: %v", err)
	}

	// Legacy single-event JSON migration test
	legacyPath := filepath.Join(tmpDir, "legacy.json")
	legacyJSON := `{
  "event": {
    "id": "legacy-event-1",
    "title": "Intercambio Viejo",
    "description": "Desc",
    "budget": "$20",
    "status": "registering",
    "created_at": "2026-11-16T10:28:18Z",
    "admin_key": "LEGACYKEY123"
  },
  "invite_codes": {
    "SANTA-AAAA-BBBB": {
      "code": "SANTA-AAAA-BBBB",
      "created_at": "2026-11-16T10:28:18Z",
      "used": true,
      "participant_id": "p-legacy-1"
    }
  },
  "participants": {
    "p-legacy-1": {
      "id": "p-legacy-1",
      "name": "Miguel",
      "invite_code": "SANTA-AAAA-BBBB",
      "family_id": "p-legacy-1",
      "is_head": true,
      "session_token": "tok-1",
      "registered_at": "2026-11-16T10:30:00Z"
    }
  }
}`
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0600); err != nil {
		t.Fatal(err)
	}
	migrated, err := NewStore(legacyPath, "")
	if err != nil {
		t.Fatalf("failed to load legacy store: %v", err)
	}
	if migrated.GetAdminKey() != "LEGACYKEY123" {
		t.Fatalf("expected migrated admin key LEGACYKEY123, got %s", migrated.GetAdminKey())
	}
	invLegacy, ok := migrated.GetInviteCode("SANTA-AAAA-BBBB")
	if !ok || invLegacy.RaffleID != "legacy-event-1" {
		t.Fatalf("expected legacy invite code migrated to legacy-event-1, got %+v", invLegacy)
	}
	pLegacy, ok := migrated.GetParticipant("p-legacy-1")
	if !ok || pLegacy.RaffleID != "legacy-event-1" {
		t.Fatalf("expected legacy participant migrated to legacy-event-1, got %+v", pLegacy)
	}
}
