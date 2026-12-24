package handlers

import (
	"crypto/subtle"
	"embed"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"secret_santa/config"
	"secret_santa/logic"
	"secret_santa/models"
	"secret_santa/storage"
)

const (
	cookieParticipantSession = "intercambio_session"
	cookieAdminSession       = "intercambio_admin_session"
	sessionDurationSec       = 86400 * 365 // 1 year
)

type Server struct {
	cfg       *config.Config
	store     *storage.Store
	templates map[string]*template.Template
	staticFS  http.FileSystem
}

type FamilyMemberView struct {
	Participant models.Participant
	Receiver    models.Participant
}

// NewServer initializes the server with templates and handlers
func NewServer(cfg *config.Config, store *storage.Store, tmplFS embed.FS, staticFS http.FileSystem) (*Server, error) {
	pages := []string{"index.html", "join.html", "reveal.html", "admin.html"}
	templates := make(map[string]*template.Template)

	for _, page := range pages {
		t, err := template.ParseFS(tmplFS, "templates/layout.html", "templates/"+page)
		if err != nil {
			return nil, fmt.Errorf("error al analizar plantilla %s: %w", page, err)
		}
		templates[page] = t
	}

	return &Server{
		cfg:       cfg,
		store:     store,
		templates: templates,
		staticFS:  staticFS,
	}, nil
}

// RegisterRoutes sets up all HTTP routes
func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	// Static assets
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(s.staticFS)))

	// Flujos de participantes
	mux.HandleFunc("GET /{$}", s.handleHome)
	mux.HandleFunc("GET /code-redirect", s.handleCodeRedirect)
	mux.HandleFunc("GET /join/{code}", s.handleJoinPage)
	mux.HandleFunc("POST /join/{code}", s.handleJoinSubmit)
	mux.HandleFunc("POST /family/add", s.handleFamilyAdd)
	mux.HandleFunc("POST /family/delete", s.handleFamilyDelete)
	mux.HandleFunc("GET /reveal", s.handleRevealSession)
	mux.HandleFunc("GET /reveal/{code}", s.handleRevealCode)
	mux.HandleFunc("GET /logout", s.handleParticipantLogout)

	// Panel de Control del Organizador
	mux.HandleFunc("GET /admin", s.handleAdminDashboard)
	mux.HandleFunc("GET /admin/logout", s.handleAdminLogout)
	mux.HandleFunc("POST /admin/raffles", s.requireAdmin(s.handleAdminCreateRaffle))
	mux.HandleFunc("POST /admin/delete-raffle", s.requireAdmin(s.handleAdminDeleteRaffle))
	mux.HandleFunc("POST /admin/generate-codes", s.requireAdmin(s.handleAdminGenerateCodes))
	mux.HandleFunc("POST /admin/roll", s.requireAdmin(s.handleAdminRoll))
	mux.HandleFunc("POST /admin/reset-draw", s.requireAdmin(s.handleAdminResetDraw))
	mux.HandleFunc("POST /admin/delete-participant", s.requireAdmin(s.handleAdminDeleteParticipant))
	mux.HandleFunc("POST /admin/update-event", s.requireAdmin(s.handleAdminUpdateEvent))
	mux.HandleFunc("POST /admin/unlock-code", s.requireAdmin(s.handleAdminUnlockCode))
	mux.HandleFunc("POST /admin/lock-code", s.requireAdmin(s.handleAdminLockCode))
}

// render renders a full page using layout.html and the specific sub-template
func (s *Server) render(w http.ResponseWriter, tmplName string, data any) {
	tmpl, ok := s.templates[tmplName]
	if !ok {
		log.Printf("Plantilla no encontrada: %s", tmplName)
		http.Error(w, "Error interno del servidor", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	err := tmpl.ExecuteTemplate(w, "layout", data)
	if err != nil {
		log.Printf("Error al renderizar plantilla (%s): %v", tmplName, err)
		http.Error(w, "Error interno del servidor", http.StatusInternalServerError)
	}
}

// Participant Session Helpers
func (s *Server) getParticipantFromSession(r *http.Request) (models.Participant, bool) {
	cookie, err := r.Cookie(cookieParticipantSession)
	if err != nil || cookie.Value == "" {
		return models.Participant{}, false
	}
	return s.store.GetParticipantBySession(cookie.Value)
}

func (s *Server) setParticipantSession(w http.ResponseWriter, p models.Participant) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieParticipantSession,
		Value:    p.SessionToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   sessionDurationSec,
	})
}

func (s *Server) homeBanner() (string, string) {
	raffles := s.store.ListRaffles()
	if len(raffles) == 1 {
		return raffles[0].Title, raffles[0].Description
	}
	return "Intercambio de Regalos 🎁", "Ingresa tu código de invitación para unirte o consultar tu intercambio."
}

// handleHome renders welcome/code input page, or redirects to /reveal if already logged in!
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.getParticipantFromSession(r); ok {
		http.Redirect(w, r, "/reveal", http.StatusSeeOther)
		return
	}

	title, desc := s.homeBanner()
	s.render(w, "index.html", map[string]any{
		"Title":            "Bienvenido",
		"EventTitle":       title,
		"EventDescription": desc,
		"Error":            r.URL.Query().Get("error"),
		"Success":          r.URL.Query().Get("success"),
	})
}

// handleCodeRedirect redirects user-entered code from home page to /join/{code}
func (s *Server) handleCodeRedirect(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("code")))
	if code == "" {
		http.Redirect(w, r, "/?error=Por+favor+ingresa+un+código+de+invitación", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/join/"+url.PathEscape(code), http.StatusSeeOther)
}

// handleJoinPage shows the registration form or starts session if already registered
func (s *Server) handleJoinPage(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
	homeTitle, homeDesc := s.homeBanner()

	inv, exists := s.store.GetInviteCode(code)
	if !exists {
		s.render(w, "index.html", map[string]any{
			"Title":            "Código Inválido",
			"EventTitle":       homeTitle,
			"EventDescription": homeDesc,
			"Error":            fmt.Sprintf("El código de invitación '%s' no es válido. Por favor revisa tu enlace.", code),
		})
		return
	}

	event, hasRaffle := s.store.GetRaffle(inv.RaffleID)
	if !hasRaffle {
		s.render(w, "index.html", map[string]any{
			"Title":            "Sorteo No Encontrado",
			"EventTitle":       homeTitle,
			"EventDescription": homeDesc,
			"Error":            "El sorteo asociado a este código de invitación ya no existe.",
		})
		return
	}

	// Si el código ya fue utilizado:
	// Solo el navegador que ya tenga la sesión activa de este participante puede acceder.
	// Si alguien más obtiene el enlace, no podrá utilizarlo ni suplantar al participante,
	// salvo que el organizador haya habilitado el código para un nuevo dispositivo (AllowReclaim).
	if inv.Used {
		sessionParticipant, hasSession := s.getParticipantFromSession(r)
		p, hasP := s.store.GetParticipantByCode(code)
		if hasSession && hasP && sessionParticipant.RaffleID == p.RaffleID && (sessionParticipant.ID == p.ID || sessionParticipant.FamilyID == p.FamilyID) {
			http.Redirect(w, r, "/reveal", http.StatusSeeOther)
			return
		}

		// Si el organizador habilitó el código para ser usado en un nuevo dispositivo:
		if inv.AllowReclaim {
			claimed, err := s.store.ClaimReclaim(code)
			if err == nil && claimed != nil {
				s.setParticipantSession(w, *claimed)
				http.Redirect(w, r, "/reveal?success=¡Bienvenido+de+nuevo!+Tu+acceso+ha+sido+activado+en+este+dispositivo.", http.StatusSeeOther)
				return
			}
		}

		errMsg := r.URL.Query().Get("error")
		if errMsg == "" {
			errMsg = fmt.Sprintf("El código de invitación '%s' ya fue utilizado. Si cambiaste de dispositivo, cerraste sesión por error o perdiste tu acceso, contacta al organizador para que habilite tu enlace.", code)
		}

		s.render(w, "index.html", map[string]any{
			"Title":            "Código Ya Utilizado",
			"EventTitle":       event.Title,
			"EventDescription": event.Description,
			"Error":            errMsg,
		})
		return
	}

	// Si el sorteo ya se realizó, el registro está cerrado
	if event.Status == models.StatusDrawn {
		s.render(w, "index.html", map[string]any{
			"Title":            "Registro Cerrado",
			"EventTitle":       event.Title,
			"EventDescription": event.Description,
			"Error":            "¡El sorteo del intercambio ya se realizó! El registro se encuentra cerrado.",
		})
		return
	}

	var currentP *models.Participant
	if p, ok := s.getParticipantFromSession(r); ok && p.RaffleID == event.ID {
		currentP = &p
	}

	s.render(w, "join.html", map[string]any{
		"Title":              "Registro - " + event.Title,
		"EventTitle":         event.Title,
		"EventDescription":   event.Description,
		"Code":               code,
		"Budget":             event.Budget,
		"CurrentParticipant": currentP,
		"Error":              r.URL.Query().Get("error"),
		"FormName":           r.URL.Query().Get("name"),
		"FormWishlist":       r.URL.Query().Get("wishlist"),
	})
}

// handleJoinSubmit processes the registration form submission including optional family members
func (s *Server) handleJoinSubmit(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
	if err := r.ParseForm(); err != nil {
		redirectWithError(w, r, fmt.Sprintf("/join/%s", code), "Error al procesar el formulario", "", "")
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	wishlist := strings.TrimSpace(r.FormValue("wishlist"))

	if name == "" {
		redirectWithError(w, r, fmt.Sprintf("/join/%s", code), "El nombre es obligatorio", name, wishlist)
		return
	}

	participant, err := s.store.RegisterParticipant(code, name, wishlist)
	if err != nil {
		redirectWithError(w, r, fmt.Sprintf("/join/%s", code), err.Error(), name, wishlist)
		return
	}

	// Registrar familiares adicionales si se especificaron
	familyNames := r.Form["family_name[]"]
	if len(familyNames) == 0 {
		familyNames = r.Form["family_name"]
	}
	familyWishlists := r.Form["family_wishlist[]"]
	if len(familyWishlists) == 0 {
		familyWishlists = r.Form["family_wishlist"]
	}

	for i, fName := range familyNames {
		cleanFName := strings.TrimSpace(fName)
		if cleanFName == "" {
			continue
		}
		var fWish string
		if i < len(familyWishlists) {
			fWish = strings.TrimSpace(familyWishlists[i])
		}
		_, _ = s.store.AddFamilyMember(participant.ID, cleanFName, fWish)
	}

	log.Printf("[REGISTRADO] Participante titular %s registrado con código %s", participant.Name, code)

	// Inicia sesión automáticamente con la cookie
	s.setParticipantSession(w, *participant)

	http.Redirect(w, r, "/reveal?success=¡Bienvenido+al+intercambio!+Tu+sesión+ha+sido+iniciada.", http.StatusSeeOther)
}

// handleFamilyAdd allows a logged-in participant to add a family member before the draw
func (s *Server) handleFamilyAdd(w http.ResponseWriter, r *http.Request) {
	participant, ok := s.getParticipantFromSession(r)
	if !ok {
		http.Redirect(w, r, "/?error=Debes+iniciar+sesión+para+agregar+familiares.", http.StatusSeeOther)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	wishlist := strings.TrimSpace(r.FormValue("wishlist"))

	if name == "" {
		http.Redirect(w, r, "/reveal?error=El+nombre+del+familiar+no+puede+estar+vacío.", http.StatusSeeOther)
		return
	}

	_, err := s.store.AddFamilyMember(participant.ID, name, wishlist)
	if err != nil {
		http.Redirect(w, r, "/reveal?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/reveal?success=¡%s+ha+sido+agregado(a)+al+intercambio!", url.QueryEscape(name)), http.StatusSeeOther)
}

// handleFamilyDelete allows a logged-in participant to remove a family member before the draw
func (s *Server) handleFamilyDelete(w http.ResponseWriter, r *http.Request) {
	participant, ok := s.getParticipantFromSession(r)
	if !ok {
		http.Redirect(w, r, "/?error=Debes+iniciar+sesión.", http.StatusSeeOther)
		return
	}

	memberID := strings.TrimSpace(r.FormValue("member_id"))
	if memberID == "" {
		http.Redirect(w, r, "/reveal?error=Familiar+inválido.", http.StatusSeeOther)
		return
	}

	err := s.store.DeleteFamilyMember(participant.ID, memberID)
	if err != nil {
		http.Redirect(w, r, "/reveal?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}

	http.Redirect(w, r, "/reveal?success=Familiar+removido+del+intercambio.", http.StatusSeeOther)
}

func redirectWithError(w http.ResponseWriter, r *http.Request, targetURL, errMsg, name, wishlist string) {
	q := url.Values{}
	q.Set("error", errMsg)
	if name != "" {
		q.Set("name", name)
	}
	if wishlist != "" {
		q.Set("wishlist", wishlist)
	}
	http.Redirect(w, r, targetURL+"?"+q.Encode(), http.StatusSeeOther)
}

// handleRevealSession displays the participant's status based on their active session cookie
func (s *Server) handleRevealSession(w http.ResponseWriter, r *http.Request) {
	participant, ok := s.getParticipantFromSession(r)
	if !ok {
		http.Redirect(w, r, "/?error=Por+favor+ingresa+tu+código+de+invitación+para+consultar+tu+intercambio.", http.StatusSeeOther)
		return
	}

	s.renderParticipantReveal(w, r, participant)
}

// handleRevealCode displays participant status via code, and refreshes their session cookie
func (s *Server) handleRevealCode(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))

	participant, exists := s.store.GetParticipantByCode(code)
	if !exists {
		inv, invExists := s.store.GetInviteCode(code)
		if invExists && !inv.Used {
			http.Redirect(w, r, "/join/"+url.PathEscape(code), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/?error=No+se+encontró+ningún+registro+para+este+código+de+invitación.", http.StatusSeeOther)
		return
	}

	// Solo permitir ver el intercambio si el navegador actual ya tiene la sesión del participante
	sessionParticipant, hasSession := s.getParticipantFromSession(r)
	if !hasSession || sessionParticipant.RaffleID != participant.RaffleID || (sessionParticipant.ID != participant.ID && sessionParticipant.FamilyID != participant.FamilyID) {
		// Verificar si el organizador habilitó el código para un nuevo dispositivo:
		inv, invExists := s.store.GetInviteCode(code)
		if invExists && inv.AllowReclaim {
			claimed, err := s.store.ClaimReclaim(code)
			if err == nil && claimed != nil {
				s.setParticipantSession(w, *claimed)
				http.Redirect(w, r, "/reveal?success=¡Bienvenido+de+nuevo!+Tu+acceso+ha+sido+activado+en+este+dispositivo.", http.StatusSeeOther)
				return
			}
		}

		http.Redirect(w, r, "/?error=Este+código+ya+fue+utilizado+y+solo+puede+verse+desde+el+navegador+donde+se+registró.+Si+necesitas+abrirlo+aquí,+pide+al+organizador+que+lo+desbloquee.", http.StatusSeeOther)
		return
	}

	// Mantener sesión abierta en este navegador
	s.setParticipantSession(w, participant)

	s.renderParticipantReveal(w, r, participant)
}

func (s *Server) renderParticipantReveal(w http.ResponseWriter, r *http.Request, participant models.Participant) {
	event, ok := s.store.GetRaffle(participant.RaffleID)
	if !ok {
		event = s.store.GetDefaultRaffle()
	}

	familyID := participant.FamilyID
	if familyID == "" {
		familyID = participant.ID
	}
	allFamilyMembers := s.store.GetFamilyMembers(familyID)
	var familyMembers []models.Participant
	for _, m := range allFamilyMembers {
		if m.RaffleID == participant.RaffleID {
			familyMembers = append(familyMembers, m)
		}
	}
	if len(familyMembers) == 0 {
		familyMembers = []models.Participant{participant}
	}

	var memberViews []FamilyMemberView
	for _, m := range familyMembers {
		var receiver models.Participant
		if event.Status == models.StatusDrawn && m.ReceiverID != "" {
			if rec, found := s.store.GetParticipant(m.ReceiverID); found && rec.RaffleID == participant.RaffleID {
				receiver = rec
			}
		}
		memberViews = append(memberViews, FamilyMemberView{
			Participant: m,
			Receiver:    receiver,
		})
	}

	var headReceiver models.Participant
	if event.Status == models.StatusDrawn && participant.ReceiverID != "" {
		if rec, found := s.store.GetParticipant(participant.ReceiverID); found && rec.RaffleID == participant.RaffleID {
			headReceiver = rec
		}
	}

	s.render(w, "reveal.html", map[string]any{
		"Title":              fmt.Sprintf("Intercambio - %s", participant.Name),
		"EventTitle":         event.Title,
		"EventDescription":   event.Description,
		"Status":             event.Status,
		"Participant":        participant,
		"CurrentParticipant": &participant,
		"FamilyMembers":      memberViews,
		"HasFamily":          len(memberViews) > 1,
		"Receiver":           headReceiver,
		"Budget":             event.Budget,
		"Success":            r.URL.Query().Get("success"),
		"Error":              r.URL.Query().Get("error"),
	})
}

// handleParticipantLogout logs out the participant
func (s *Server) handleParticipantLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieParticipantSession,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
	http.Redirect(w, r, "/?success=Has+cerrado+sesión+correctamente.", http.StatusSeeOther)
}

// Admin Authentication Helpers
func (s *Server) isAdminAuthenticated(r *http.Request) bool {
	adminKey := s.store.GetAdminKey()
	if adminKey == "" {
		return false
	}

	if key := r.URL.Query().Get("key"); key != "" {
		if subtle.ConstantTimeCompare([]byte(key), []byte(adminKey)) == 1 {
			return true
		}
	}

	cookie, err := r.Cookie(cookieAdminSession)
	if err == nil && cookie.Value != "" {
		if subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(adminKey)) == 1 {
			return true
		}
	}

	return false
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.isAdminAuthenticated(r) {
			http.Redirect(w, r, "/admin?error=Se+requiere+acceso+de+organizador.", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func (s *Server) adminRedirect(w http.ResponseWriter, r *http.Request, raffleID, param, msg string) {
	q := url.Values{}
	if raffleID != "" {
		q.Set("raffle", raffleID)
	}
	if param != "" && msg != "" {
		q.Set(param, msg)
	}
	http.Redirect(w, r, "/admin?"+q.Encode(), http.StatusSeeOther)
}

func (s *Server) resolveAdminRaffleID(r *http.Request) string {
	raffleID := strings.TrimSpace(r.FormValue("raffle_id"))
	if raffleID == "" {
		raffleID = strings.TrimSpace(r.URL.Query().Get("raffle"))
	}
	if raffleID == "" {
		raffleID = s.store.GetDefaultRaffle().ID
	}
	return raffleID
}

// handleAdminDashboard renders organizer control panel
func (s *Server) handleAdminDashboard(w http.ResponseWriter, r *http.Request) {
	adminKey := s.store.GetAdminKey()
	isAuth := s.isAdminAuthenticated(r)

	if key := r.URL.Query().Get("key"); key != "" && isAuth {
		http.SetCookie(w, &http.Cookie{
			Name:     cookieAdminSession,
			Value:    adminKey,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   sessionDurationSec,
		})
	}

	if !isAuth {
		title, desc := s.homeBanner()
		s.render(w, "admin.html", map[string]any{
			"Title":            "Acceso del Organizador",
			"EventTitle":       title,
			"EventDescription": desc,
			"IsAuthenticated":  false,
			"Error":            r.URL.Query().Get("error"),
		})
		return
	}

	raffles := s.store.ListRaffles()
	selectedID := strings.TrimSpace(r.URL.Query().Get("raffle"))
	var event models.Event
	foundSelected := false
	for _, rf := range raffles {
		if rf.ID == selectedID {
			event = rf
			foundSelected = true
			break
		}
	}
	if !foundSelected {
		if len(raffles) > 0 {
			event = raffles[0]
		} else {
			event = s.store.GetDefaultRaffle()
		}
	}

	type raffleSummary struct {
		models.Event
		ParticipantCount int
		UnusedCodes      int
		IsActive         bool
	}

	raffleSummaries := make([]raffleSummary, len(raffles))
	for i, rf := range raffles {
		rParticipants := s.store.ListParticipantsByRaffle(rf.ID)
		rCodes := s.store.ListInviteCodesByRaffle(rf.ID)
		unused := 0
		for _, c := range rCodes {
			if !c.Used {
				unused++
			}
		}
		raffleSummaries[i] = raffleSummary{
			Event:            rf,
			ParticipantCount: len(rParticipants),
			UnusedCodes:      unused,
			IsActive:         rf.ID == event.ID,
		}
	}

	participants := s.store.ListParticipantsByRaffle(event.ID)
	sort.Slice(participants, func(i, j int) bool {
		return participants[i].RegisteredAt.Before(participants[j].RegisteredAt)
	})

	type participantView struct {
		models.Participant
		ReceiverName string
		FamilyLabel  string
	}

	pViews := make([]participantView, len(participants))
	pMap := make(map[string]models.Participant)
	familyMemberCount := make(map[string]int)

	for _, p := range participants {
		pMap[p.ID] = p
		fID := p.FamilyID
		if fID == "" {
			fID = p.ID
		}
		familyMemberCount[fID]++
	}

	for i, p := range participants {
		recName := "Sin asignar"
		if p.ReceiverID != "" {
			if rec, ok := pMap[p.ReceiverID]; ok {
				recName = rec.Name
			}
		}

		fID := p.FamilyID
		if fID == "" {
			fID = p.ID
		}

		fLabel := ""
		if familyMemberCount[fID] > 1 {
			if p.IsHead {
				fLabel = fmt.Sprintf("Familia de %s (Titular)", p.FamilyName)
			} else {
				fLabel = fmt.Sprintf("Familia de %s (Familiar)", p.FamilyName)
			}
		} else {
			fLabel = "Individual"
		}

		pViews[i] = participantView{
			Participant:  p,
			ReceiverName: recName,
			FamilyLabel:  fLabel,
		}
	}

	codes := s.store.ListInviteCodesByRaffle(event.ID)
	sort.Slice(codes, func(i, j int) bool {
		return codes[i].CreatedAt.Before(codes[j].CreatedAt)
	})

	type codeView struct {
		models.InviteCode
		ParticipantName string
		InviteURL       string
	}

	cViews := make([]codeView, len(codes))
	unusedCount := 0
	for i, c := range codes {
		pName := ""
		if c.Used && c.ParticipantID != "" {
			if p, ok := pMap[c.ParticipantID]; ok {
				pName = p.Name
			}
		} else {
			unusedCount++
		}
		cViews[i] = codeView{
			InviteCode:      c,
			ParticipantName: pName,
			InviteURL:       s.cfg.FormatInviteLink(c.Code),
		}
	}

	s.render(w, "admin.html", map[string]any{
		"Title":            "Panel del Organizador - " + event.Title,
		"EventTitle":       event.Title,
		"EventDescription": event.Description,
		"IsAuthenticated":  true,
		"Event":            event,
		"Raffles":          raffleSummaries,
		"CanDeleteRaffle":  len(raffleSummaries) > 1,
		"Participants":     pViews,
		"InviteCodes":      cViews,
		"Stats": map[string]int{
			"ParticipantCount": len(participants),
			"TotalCodes":       len(codes),
			"UnusedCodes":      unusedCount,
			"RaffleCount":      len(raffles),
		},
		"Error":   r.URL.Query().Get("error"),
		"Success": r.URL.Query().Get("success"),
	})
}

// handleAdminCreateRaffle creates a new independent raffle under the same admin
func (s *Server) handleAdminCreateRaffle(w http.ResponseWriter, r *http.Request) {
	title := strings.TrimSpace(r.FormValue("title"))
	desc := strings.TrimSpace(r.FormValue("description"))
	budget := strings.TrimSpace(r.FormValue("budget"))
	initialCodesStr := strings.TrimSpace(r.FormValue("initial_codes"))

	raffle, err := s.store.CreateRaffle(title, desc, budget)
	if err != nil {
		s.adminRedirect(w, r, "", "error", "Error al crear sorteo: "+err.Error())
		return
	}

	initialCodes := 5
	if initialCodesStr != "" {
		if n, parseErr := strconv.Atoi(initialCodesStr); parseErr == nil && n >= 0 {
			initialCodes = n
		}
	}
	if initialCodes > 100 {
		initialCodes = 100
	}
	if initialCodes > 0 {
		_, _ = s.store.GenerateInviteCodesForRaffle(raffle.ID, initialCodes)
	}

	log.Printf("[SORTEO CREADO] Nuevo sorteo '%s' (%s) con %d códigos iniciales", raffle.Title, raffle.ID, initialCodes)
	s.adminRedirect(w, r, raffle.ID, "success", fmt.Sprintf("¡Sorteo '%s' creado con éxito!", raffle.Title))
}

// handleAdminDeleteRaffle removes a raffle and all its members/codes
func (s *Server) handleAdminDeleteRaffle(w http.ResponseWriter, r *http.Request) {
	raffleID := strings.TrimSpace(r.FormValue("raffle_id"))
	if raffleID == "" {
		s.adminRedirect(w, r, "", "error", "Sorteo inválido.")
		return
	}

	if err := s.store.DeleteRaffle(raffleID); err != nil {
		s.adminRedirect(w, r, raffleID, "error", err.Error())
		return
	}

	s.adminRedirect(w, r, "", "success", "Sorteo eliminado junto con sus participantes y enlaces.")
}

// handleAdminLogout logs out the admin
func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieAdminSession,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
	http.Redirect(w, r, "/admin?success=Sesión+de+organizador+cerrada.", http.StatusSeeOther)
}

// handleAdminGenerateCodes generates new invite codes for the selected raffle
func (s *Server) handleAdminGenerateCodes(w http.ResponseWriter, r *http.Request) {
	raffleID := s.resolveAdminRaffleID(r)
	countStr := r.FormValue("count")
	count, err := strconv.Atoi(countStr)
	if err != nil || count <= 0 {
		count = 5
	}
	if count > 100 {
		count = 100
	}

	newCodes, err := s.store.GenerateInviteCodesForRaffle(raffleID, count)
	if err != nil {
		s.adminRedirect(w, r, raffleID, "error", "Error al generar códigos: "+err.Error())
		return
	}

	s.adminRedirect(w, r, raffleID, "success", fmt.Sprintf("¡Se generaron con éxito %d enlaces de invitación nuevos!", len(newCodes)))
}

// handleAdminRoll executes the draw strictly for the selected raffle
func (s *Server) handleAdminRoll(w http.ResponseWriter, r *http.Request) {
	raffleID := s.resolveAdminRaffleID(r)
	participants := s.store.ListParticipantsByRaffle(raffleID)

	assignments, err := logic.PerformDraw(participants)
	if err != nil {
		s.adminRedirect(w, r, raffleID, "error", "Error en el sorteo: "+err.Error())
		return
	}

	if err := s.store.SaveDrawResultsForRaffle(raffleID, assignments); err != nil {
		s.adminRedirect(w, r, raffleID, "error", "Error al guardar los resultados: "+err.Error())
		return
	}

	log.Printf("[SORTEO REALIZADO] ¡%d participantes asignados con éxito en el sorteo %s!", len(assignments), raffleID)

	s.adminRedirect(w, r, raffleID, "success", "¡Sorteo del intercambio realizado con éxito! Los participantes ya pueden ver a quién les tocó.")
}

// handleAdminResetDraw resets the draw for the selected raffle
func (s *Server) handleAdminResetDraw(w http.ResponseWriter, r *http.Request) {
	raffleID := s.resolveAdminRaffleID(r)
	if err := s.store.ResetDrawForRaffle(raffleID); err != nil {
		s.adminRedirect(w, r, raffleID, "error", "Error al reiniciar el sorteo: "+err.Error())
		return
	}

	s.adminRedirect(w, r, raffleID, "success", "El sorteo ha sido reiniciado. El registro está abierto nuevamente.")
}

// handleAdminDeleteParticipant removes a participant before the draw
func (s *Server) handleAdminDeleteParticipant(w http.ResponseWriter, r *http.Request) {
	explicitRaffleID := strings.TrimSpace(r.FormValue("raffle_id"))
	if explicitRaffleID == "" {
		explicitRaffleID = strings.TrimSpace(r.URL.Query().Get("raffle"))
	}
	raffleID := explicitRaffleID
	if p, ok := s.store.GetParticipant(r.FormValue("participant_id")); ok {
		if explicitRaffleID != "" && p.RaffleID != explicitRaffleID {
			s.adminRedirect(w, r, explicitRaffleID, "error", "El participante no pertenece a este sorteo.")
			return
		}
		if raffleID == "" {
			raffleID = p.RaffleID
		}
	}
	if raffleID == "" {
		raffleID = s.store.GetDefaultRaffle().ID
	}

	pID := r.FormValue("participant_id")
	if err := s.store.DeleteParticipant(pID); err != nil {
		s.adminRedirect(w, r, raffleID, "error", err.Error())
		return
	}

	s.adminRedirect(w, r, raffleID, "success", "Participante eliminado del intercambio.")
}

// handleAdminUpdateEvent updates editable raffle metadata
func (s *Server) handleAdminUpdateEvent(w http.ResponseWriter, r *http.Request) {
	raffleID := s.resolveAdminRaffleID(r)
	title := r.FormValue("title")
	desc := r.FormValue("description")
	budget := r.FormValue("budget")

	if err := s.store.UpdateRaffle(raffleID, title, desc, budget); err != nil {
		s.adminRedirect(w, r, raffleID, "error", err.Error())
		return
	}

	s.adminRedirect(w, r, raffleID, "success", "¡Configuración del intercambio actualizada con éxito!")
}

// handleAdminUnlockCode allows a registered code to be used one more time on a new browser/device
func (s *Server) handleAdminUnlockCode(w http.ResponseWriter, r *http.Request) {
	explicitRaffleID := strings.TrimSpace(r.FormValue("raffle_id"))
	if explicitRaffleID == "" {
		explicitRaffleID = strings.TrimSpace(r.URL.Query().Get("raffle"))
	}
	raffleID := explicitRaffleID
	code := r.FormValue("code")
	if inv, ok := s.store.GetInviteCode(code); ok {
		if explicitRaffleID != "" && inv.RaffleID != explicitRaffleID {
			s.adminRedirect(w, r, explicitRaffleID, "error", "El código no pertenece a este sorteo.")
			return
		}
		if raffleID == "" {
			raffleID = inv.RaffleID
		}
	}
	if raffleID == "" {
		raffleID = s.store.GetDefaultRaffle().ID
	}
	if err := s.store.UnlockInviteCode(code); err != nil {
		s.adminRedirect(w, r, raffleID, "error", err.Error())
		return
	}
	s.adminRedirect(w, r, raffleID, "success", fmt.Sprintf("Enlace desbloqueado para el código %s. Ahora puede abrirse en un nuevo dispositivo.", code))
}

// handleAdminLockCode re-locks a code that was previously unlocked
func (s *Server) handleAdminLockCode(w http.ResponseWriter, r *http.Request) {
	explicitRaffleID := strings.TrimSpace(r.FormValue("raffle_id"))
	if explicitRaffleID == "" {
		explicitRaffleID = strings.TrimSpace(r.URL.Query().Get("raffle"))
	}
	raffleID := explicitRaffleID
	code := r.FormValue("code")
	if inv, ok := s.store.GetInviteCode(code); ok {
		if explicitRaffleID != "" && inv.RaffleID != explicitRaffleID {
			s.adminRedirect(w, r, explicitRaffleID, "error", "El código no pertenece a este sorteo.")
			return
		}
		if raffleID == "" {
			raffleID = inv.RaffleID
		}
	}
	if raffleID == "" {
		raffleID = s.store.GetDefaultRaffle().ID
	}
	if err := s.store.LockInviteCode(code); err != nil {
		s.adminRedirect(w, r, raffleID, "error", err.Error())
		return
	}
	s.adminRedirect(w, r, raffleID, "success", fmt.Sprintf("Enlace bloqueado para el código %s.", code))
}
