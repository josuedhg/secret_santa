package main

import (
	"embed"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"secret_santa/config"
	"secret_santa/handlers"
	"secret_santa/models"
	"secret_santa/storage"
)

//go:embed templates/*
var testTemplateFS embed.FS

//go:embed static/*
var testStaticFS embed.FS

func setupTestServer(t *testing.T) (*handlers.Server, *storage.Store, *http.ServeMux, string) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "intercambio_e2e_*")
	if err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Port:     8080,
		BaseURL:  "http://localhost:8080",
		DataPath: filepath.Join(tmpDir, "data.json"),
		AdminKey: "clave-secreta-organizador",
	}

	store, err := storage.NewStore(cfg.DataPath, cfg.AdminKey)
	if err != nil {
		t.Fatal(err)
	}

	staticSub, err := fs.Sub(testStaticFS, "static")
	if err != nil {
		t.Fatal(err)
	}

	server, err := handlers.NewServer(cfg, store, testTemplateFS, http.FS(staticSub))
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	server.RegisterRoutes(mux)

	return server, store, mux, tmpDir
}

func TestEndToEndSessionFlow(t *testing.T) {
	_, store, mux, tmpDir := setupTestServer(t)
	defer os.RemoveAll(tmpDir)

	// 1. Generar 3 códigos de invitación
	codes, err := store.GenerateInviteCodes(3)
	if err != nil {
		t.Fatalf("error al generar códigos: %v", err)
	}
	code1 := codes[0].Code
	code2 := codes[1].Code
	code3 := codes[2].Code

	// 2. GET / muestra formulario de inicio
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("se esperaba 200 OK para /, obtenido %d", rec.Code)
	}

	// 3. Registrar a Alicia con code1
	form := url.Values{}
	form.Set("name", "Alicia")
	form.Set("wishlist", "Vela aromática")

	req = httptest.NewRequest("POST", "/join/"+code1, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("se esperaba 303 See Other después de registrar, obtenido %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Location"), "/reveal") {
		t.Fatalf("se esperaba redirección a /reveal, obtenido %s", rec.Header().Get("Location"))
	}

	// Verificar cookie de sesión del participante
	cookies := rec.Result().Cookies()
	var aliciaCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == "intercambio_session" {
			aliciaCookie = c
			break
		}
	}
	if aliciaCookie == nil || aliciaCookie.Value == "" {
		t.Fatal("se esperaba cookie intercambio_session establecida")
	}

	// 4. Probar entrar a / teniendo sesión activa -> auto-redirecciona a /reveal!
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(aliciaCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/reveal" {
		t.Fatalf("se esperaba auto-redirección a /reveal para usuario conectado, obtenido %d hacia %s", rec.Code, rec.Header().Get("Location"))
	}

	// 5. Regla: Código de un solo uso - intentar usar code1 otra vez
	form.Set("name", "Mónica")
	req = httptest.NewRequest("POST", "/join/"+code1, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if !strings.Contains(rec.Header().Get("Location"), "utilizado") {
		t.Fatalf("se esperaba error de código ya utilizado, obtenido %s", rec.Header().Get("Location"))
	}

	// 6. Regla: Nombres duplicados no permitidos - intentar registrar "alicia" con code2
	form.Set("name", "alicia")
	req = httptest.NewRequest("POST", "/join/"+code2, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if !strings.Contains(rec.Header().Get("Location"), "registrado") {
		t.Fatalf("se esperaba error de nombre duplicado, obtenido %s", rec.Header().Get("Location"))
	}

	// 7. Registrar a Roberto con code2 y Carlos con code3
	form.Set("name", "Roberto")
	form.Set("wishlist", "Taza para café")
	req = httptest.NewRequest("POST", "/join/"+code2, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("falló registro de Roberto: %d", rec.Code)
	}

	form.Set("name", "Carlos")
	form.Set("wishlist", "Chocolate amargo")
	req = httptest.NewRequest("POST", "/join/"+code3, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("falló registro de Carlos: %d", rec.Code)
	}

	// 8. Revisar estado de Alicia antes del sorteo
	req = httptest.NewRequest("GET", "/reveal", nil)
	req.AddCookie(aliciaCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("se esperaba 200 OK para reveal, obtenido %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Sorteo pendiente") {
		t.Fatal("se esperaba mensaje de Sorteo pendiente antes de sortear")
	}

	// 9. Organizador accede con clave URL param /admin?key=clave-secreta-organizador
	req = httptest.NewRequest("GET", "/admin?key=clave-secreta-organizador", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("se esperaba 200 OK para panel de organizador, obtenido %d", rec.Code)
	}

	var adminCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "intercambio_admin_session" {
			adminCookie = c
			break
		}
	}
	if adminCookie == nil || adminCookie.Value == "" {
		t.Fatal("se esperaba cookie intercambio_admin_session establecida")
	}

	// 10. Organizador realiza el sorteo
	req = httptest.NewRequest("POST", "/admin/roll", nil)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "success") {
		t.Fatalf("se esperaba redirección con éxito tras sorteo, obtenido %d, loc: %s", rec.Code, rec.Header().Get("Location"))
	}

	// 11. Verificar reglas del intercambio en base de datos:
	// - Sin autoregalos
	// - Sin receptores duplicados
	// - Todos dan 1 y reciben 1 regalo
	participants := store.ListParticipants()
	if len(participants) != 3 {
		t.Fatalf("se esperaban 3 participantes, obtenido %d", len(participants))
	}

	receivers := make(map[string]bool)
	for _, p := range participants {
		if p.ReceiverID == "" {
			t.Fatalf("participante %s no tiene receptor asignado", p.Name)
		}
		if p.ReceiverID == p.ID {
			t.Fatalf("VIOLACIÓN DE REGLA: ¡el participante %s se autoregaló!", p.Name)
		}
		if receivers[p.ReceiverID] {
			t.Fatalf("VIOLACIÓN DE REGLA: ¡receptor duplicado %s!", p.ReceiverID)
		}
		receivers[p.ReceiverID] = true
	}

	if len(receivers) != 3 {
		t.Fatalf("se esperaban 3 receptores distintos, obtenido %d", len(receivers))
	}

	// 12. Revisar página de Alicia DESPUÉS del sorteo usando su cookie de sesión
	req = httptest.NewRequest("GET", "/reveal", nil)
	req.AddCookie(aliciaCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("se esperaba 200 OK tras sorteo, obtenido %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "¡Toca para descubrir a quién le regalas!") {
		t.Fatal("se esperaba tarjeta interactiva para revelar match tras el sorteo")
	}

	pAlicia, _ := store.GetParticipantByCode(code1)
	receiver, _ := store.GetParticipant(pAlicia.ReceiverID)
	if !strings.Contains(body, receiver.Name) {
		t.Fatalf("se esperaba que la página de Alicia contuviera el nombre de su destinatario %s", receiver.Name)
	}
}

func TestEndToEndFamilyMembersFlow(t *testing.T) {
	_, store, mux, tmpDir := setupTestServer(t)
	defer os.RemoveAll(tmpDir)

	// 1. Generar 2 códigos de invitación
	codes, err := store.GenerateInviteCodes(2)
	if err != nil {
		t.Fatalf("error al generar códigos: %v", err)
	}
	code1 := codes[0].Code
	code2 := codes[1].Code

	// 2. Registrar a Carlos con su hijo Leo en un solo formulario
	form := url.Values{}
	form.Set("name", "Carlos Pérez")
	form.Set("wishlist", "Café molido")
	form.Add("family_name[]", "Leo Pérez")
	form.Add("family_wishlist[]", "Carritos de juguete")

	req := httptest.NewRequest("POST", "/join/"+code1, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("error en registro de Carlos: %d", rec.Code)
	}

	var carlosCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "intercambio_session" {
			carlosCookie = c
			break
		}
	}
	if carlosCookie == nil {
		t.Fatal("no se generó cookie para Carlos")
	}

	// 3. Registrar a Marta y su hija Sara con code2
	form = url.Values{}
	form.Set("name", "Marta López")
	form.Set("wishlist", "Libros de misterio")
	form.Add("family_name[]", "Sara López")
	form.Add("family_wishlist[]", "Pinturas acuarela")

	req = httptest.NewRequest("POST", "/join/"+code2, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("error en registro de Marta: %d", rec.Code)
	}

	// 4. Agregar otro miembro a la familia de Carlos usando /family/add
	form = url.Values{}
	form.Set("name", "Elena Pérez")
	form.Set("wishlist", "Muñecas")
	req = httptest.NewRequest("POST", "/family/add", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(carlosCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("error al agregar a Elena: %d", rec.Code)
	}

	// Ahora hay 5 participantes: 3 de Pérez (Carlos, Leo, Elena) y 2 de López (Marta, Sara).
	// La familia Pérez tiene 3 de 5 (> 50%).
	// Intentar sortear: debe fallar con error explicativo!
	adminReq := httptest.NewRequest("POST", "/admin/roll?key=clave-secreta-organizador", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, adminReq)
	if !strings.Contains(rec.Header().Get("Location"), "demasiados+integrantes") && !strings.Contains(rec.Header().Get("Location"), "mitad") {
		t.Fatalf("se esperaba error de restricción familiar por superar el 50%%, loc: %s", rec.Header().Get("Location"))
	}

	// 5. Eliminar a Elena usando /family/delete
	allP := store.ListParticipants()
	var elenaID string
	for _, p := range allP {
		if p.Name == "Elena Pérez" {
			elenaID = p.ID
			break
		}
	}
	if elenaID == "" {
		t.Fatal("no se encontró a Elena en los participantes")
	}

	delForm := url.Values{}
	delForm.Set("member_id", elenaID)
	req = httptest.NewRequest("POST", "/family/delete", strings.NewReader(delForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(carlosCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("falló eliminación de Elena: %d", rec.Code)
	}

	// 6. Ahora hay 4 participantes (2 de Pérez, 2 de López). El sorteo debe ser exitoso!
	adminReq = httptest.NewRequest("POST", "/admin/roll?key=clave-secreta-organizador", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, adminReq)
	if !strings.Contains(rec.Header().Get("Location"), "success") {
		t.Fatalf("el sorteo debió tener éxito con 4 participantes balanceados, loc: %s", rec.Header().Get("Location"))
	}

	// 7. Verificar que NO hay regalos intrafamiliares
	participants := store.ListParticipants()
	pMap := make(map[string]models.Participant)
	for _, p := range participants {
		pMap[p.ID] = p
	}

	for _, p := range participants {
		receiver := pMap[p.ReceiverID]
		if p.FamilyID == receiver.FamilyID {
			t.Fatalf("¡VIOLACIÓN DE REGLA FAMILIAR! %s y %s pertenecen a la misma familia %s", p.Name, receiver.Name, p.FamilyID)
		}
	}

	// 8. Revisar vista /reveal de Carlos: debe mostrar pestañas para Carlos y Leo
	req = httptest.NewRequest("GET", "/reveal", nil)
	req.AddCookie(carlosCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("se esperaba 200 OK para reveal, obtenido %d", rec.Code)
	}

	revealBody := rec.Body.String()
	if !strings.Contains(revealBody, "Carlos Pérez") || !strings.Contains(revealBody, "Leo Pérez") {
		t.Fatal("se esperaba ver a Carlos y a su hijo Leo en la página de revelación familiar")
	}
	if !strings.Contains(revealBody, "family-tab-btn") {
		t.Fatal("se esperaba encontrar botones de pestañas familiares en el HTML")
	}
}

func TestUsedCodeCannotBeAccessedByAnotherBrowser(t *testing.T) {
	_, store, mux, tmpDir := setupTestServer(t)
	defer os.RemoveAll(tmpDir)

	// 1. Generar 2 códigos
	codes, err := store.GenerateInviteCodes(2)
	if err != nil {
		t.Fatalf("error al generar códigos: %v", err)
	}
	code1 := codes[0].Code
	code2 := codes[1].Code

	// 2. Participante A se registra con code1
	form := url.Values{}
	form.Set("name", "Alicia")
	form.Set("wishlist", "Libros")

	req := httptest.NewRequest("POST", "/join/"+code1, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("registro de Alicia falló con status %d", rec.Code)
	}

	// Obtener la cookie de Alicia
	var aliciaCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "intercambio_session" {
			aliciaCookie = c
			break
		}
	}
	if aliciaCookie == nil {
		t.Fatal("se esperaba cookie de sesión para Alicia")
	}

	// 3. Alicia (con su cookie) entra a /join/code1 -> se le redirige directamente a /reveal
	req = httptest.NewRequest("GET", "/join/"+code1, nil)
	req.AddCookie(aliciaCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/reveal" {
		t.Fatalf("se esperaba redirección a /reveal para Alicia, obtenido %d -> %s", rec.Code, rec.Header().Get("Location"))
	}

	// 4. Un tercero (sin cookie, otro navegador) intenta acceder a /join/code1
	req = httptest.NewRequest("GET", "/join/"+code1, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	// Debe mostrar la página con error de código ya utilizado y NO emitir ninguna cookie de sesión
	if rec.Code != http.StatusOK {
		t.Fatalf("se esperaba 200 OK mostrando aviso de código usado, obtenido %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "ya fue utilizado") {
		t.Fatalf("se esperaba mensaje de advertencia sobre código ya utilizado, obtenido: %s", body)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "intercambio_session" && c.Value != "" && c.MaxAge > 0 {
			t.Fatal("¡FALLO DE SEGURIDAD! Se emitió una cookie de sesión a un usuario no autorizado en /join/{code}")
		}
	}

	// 5. Un tercero intenta acceder a /reveal/code1 directamente
	req = httptest.NewRequest("GET", "/reveal/"+code1, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "error") {
		t.Fatalf("se esperaba rechazo y redirección con error en /reveal/{code}, obtenido %d -> %s", rec.Code, rec.Header().Get("Location"))
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "intercambio_session" && c.Value != "" && c.MaxAge > 0 {
			t.Fatal("¡FALLO DE SEGURIDAD! Se emitió cookie de sesión en /reveal/{code} a alguien sin sesión válida")
		}
	}

	// 6. Participante B se registra con code2
	form.Set("name", "Roberto")
	req = httptest.NewRequest("POST", "/join/"+code2, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var robertoCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "intercambio_session" {
			robertoCookie = c
			break
		}
	}
	if robertoCookie == nil {
		t.Fatal("se esperaba cookie de sesión para Roberto")
	}

	// 7. Roberto intenta abrir el enlace /join/code1 o /reveal/code1 de Alicia
	req = httptest.NewRequest("GET", "/join/"+code1, nil)
	req.AddCookie(robertoCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ya fue utilizado") {
		t.Fatalf("se esperaba mensaje de código ya utilizado cuando Roberto abre enlace de Alicia")
	}

	req = httptest.NewRequest("GET", "/reveal/"+code1, nil)
	req.AddCookie(robertoCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "error") {
		t.Fatalf("se esperaba redirección con error cuando Roberto intenta ver /reveal de Alicia")
	}
}

func TestAdminCanUnlockCodeForNewDevice(t *testing.T) {
	_, store, mux, tmpDir := setupTestServer(t)
	defer os.RemoveAll(tmpDir)

	// 1. Generar código y registrar a Abuelita
	codes, err := store.GenerateInviteCodes(1)
	if err != nil {
		t.Fatalf("error al generar códigos: %v", err)
	}
	code := codes[0].Code

	form := url.Values{}
	form.Set("name", "Abuelita Elena")
	form.Set("wishlist", "Bufanda de lana")

	req := httptest.NewRequest("POST", "/join/"+code, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("registro de Abuelita falló: %d", rec.Code)
	}

	// 2. Abuelita intenta abrir el enlace en una nueva tablet (sin cookies) -> Bloqueado
	tabletReq := httptest.NewRequest("GET", "/join/"+code, nil)
	tabletRec := httptest.NewRecorder()
	mux.ServeHTTP(tabletRec, tabletReq)

	if !strings.Contains(tabletRec.Body.String(), "ya fue utilizado") {
		t.Fatal("se esperaba aviso de que el código ya fue utilizado en la nueva tablet")
	}

	// 3. El organizador desbloquea el código desde el panel admin
	unlockForm := url.Values{}
	unlockForm.Set("code", code)
	adminReq := httptest.NewRequest("POST", "/admin/unlock-code?key=clave-secreta-organizador", strings.NewReader(unlockForm.Encode()))
	adminReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	adminRec := httptest.NewRecorder()
	mux.ServeHTTP(adminRec, adminReq)

	if adminRec.Code != http.StatusSeeOther || !strings.Contains(adminRec.Header().Get("Location"), "success") {
		t.Fatalf("desbloqueo por parte del admin falló, status: %d", adminRec.Code)
	}

	// Verificar estado en store
	inv, _ := store.GetInviteCode(code)
	if !inv.AllowReclaim {
		t.Fatal("el código debió marcarse con AllowReclaim = true")
	}

	// 4. Abuelita abre el enlace nuevamente en su tablet -> Éxito, obtiene la sesión y se redirige a /reveal
	tabletReq = httptest.NewRequest("GET", "/join/"+code, nil)
	tabletRec = httptest.NewRecorder()
	mux.ServeHTTP(tabletRec, tabletReq)

	if tabletRec.Code != http.StatusSeeOther || !strings.Contains(tabletRec.Header().Get("Location"), "/reveal") {
		t.Fatalf("se esperaba redirección a /reveal en la tablet, obtenido %d -> %s", tabletRec.Code, tabletRec.Header().Get("Location"))
	}

	var tabletCookie *http.Cookie
	for _, c := range tabletRec.Result().Cookies() {
		if c.Name == "intercambio_session" && c.Value != "" {
			tabletCookie = c
			break
		}
	}
	if tabletCookie == nil {
		t.Fatal("se esperaba que la tablet recibiera la cookie de sesión")
	}

	// 5. El código debió volver a bloquearse automáticamente tras el reclamo
	invAfter, _ := store.GetInviteCode(code)
	if invAfter.AllowReclaim {
		t.Fatal("el código debió re-bloquearse (AllowReclaim = false) automáticamente")
	}

	// 6. Un tercer dispositivo intenta abrir el enlace -> Bloqueado nuevamente
	thirdReq := httptest.NewRequest("GET", "/join/"+code, nil)
	thirdRec := httptest.NewRecorder()
	mux.ServeHTTP(thirdRec, thirdReq)

	if !strings.Contains(thirdRec.Body.String(), "ya fue utilizado") {
		t.Fatal("se esperaba que un tercer dispositivo no pudiera volver a usar el código")
	}

	// 7. La tablet puede consultar /reveal con su nueva cookie
	revealReq := httptest.NewRequest("GET", "/reveal", nil)
	revealReq.AddCookie(tabletCookie)
	revealRec := httptest.NewRecorder()
	mux.ServeHTTP(revealRec, revealReq)

	if revealRec.Code != http.StatusOK || !strings.Contains(revealRec.Body.String(), "Abuelita Elena") {
		t.Fatalf("la tablet debió poder ver el panel de Abuelita Elena, obtenido status: %d", revealRec.Code)
	}
}

func TestMultipleRafflesSameAdminIsolation(t *testing.T) {
	_, store, mux, tmpDir := setupTestServer(t)
	defer os.RemoveAll(tmpDir)

	raffle1 := store.GetDefaultRaffle()

	// 1. Admin logs in and creates a second raffle via HTTP
	form := url.Values{}
	form.Set("title", "Sorteo Oficina")
	form.Set("description", "Intercambio del equipo")
	form.Set("budget", "$300")
	form.Set("initial_codes", "3")

	req := httptest.NewRequest("POST", "/admin/raffles?key=clave-secreta-organizador", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "success") {
		t.Fatalf("falló creación de segundo sorteo: %d -> %s", rec.Code, rec.Header().Get("Location"))
	}

	raffles := store.ListRaffles()
	if len(raffles) != 2 {
		t.Fatalf("se esperaban 2 sorteos, se obtuvieron %d", len(raffles))
	}
	var raffle2 models.Event
	for _, r := range raffles {
		if r.ID != raffle1.ID {
			raffle2 = r
		}
	}

	// 2. Generate codes for raffle1 and get codes for raffle2
	codesR1, err := store.GenerateInviteCodesForRaffle(raffle1.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	codesR2 := store.ListInviteCodesByRaffle(raffle2.ID)
	if len(codesR2) != 3 {
		t.Fatalf("se esperaban 3 códigos iniciales en sorteo 2, se obtuvieron %d", len(codesR2))
	}

	// 3. Register participants in raffle1 ("Ana", "Beto") and raffle2 ("Ana", "Carlos", "Diana")
	register := func(code, name string) *http.Cookie {
		t.Helper()
		f := url.Values{}
		f.Set("name", name)
		req := httptest.NewRequest("POST", "/join/"+code, strings.NewReader(f.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "/reveal") {
			t.Fatalf("falló registro de %s (%s): %d -> %s", name, code, rec.Code, rec.Header().Get("Location"))
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == "intercambio_session" {
				return c
			}
		}
		t.Fatalf("no se estableció cookie para %s", name)
		return nil
	}

	anaR1Cookie := register(codesR1[0].Code, "Ana")
	register(codesR1[1].Code, "Beto")
	register(codesR2[0].Code, "Ana")
	register(codesR2[1].Code, "Carlos")

	// 4. Roll raffle1 only -> raffle2 must remain open so Diana can still join!
	rollForm := url.Values{}
	rollForm.Set("raffle_id", raffle1.ID)
	req = httptest.NewRequest("POST", "/admin/roll?key=clave-secreta-organizador", strings.NewReader(rollForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "success") {
		t.Fatalf("falló sorteo 1: %d -> %s", rec.Code, rec.Header().Get("Location"))
	}

	// Diana can still join raffle2
	register(codesR2[2].Code, "Diana")

	// 5. Roll raffle2
	rollForm.Set("raffle_id", raffle2.ID)
	req = httptest.NewRequest("POST", "/admin/roll?key=clave-secreta-organizador", strings.NewReader(rollForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "success") {
		t.Fatalf("falló sorteo 2: %d -> %s", rec.Code, rec.Header().Get("Location"))
	}

	// 6. Verify strict gift isolation between raffles
	for _, rf := range []models.Event{raffle1, raffle2} {
		parts := store.ListParticipantsByRaffle(rf.ID)
		pMap := make(map[string]models.Participant)
		for _, p := range parts {
			pMap[p.ID] = p
		}
		for _, p := range parts {
			recP, ok := pMap[p.ReceiverID]
			if !ok {
				t.Fatalf("participante %s en sorteo %s recibió un destinatario de otro sorteo (%s)", p.Name, rf.Title, p.ReceiverID)
			}
			if recP.RaffleID != rf.ID || recP.ID == p.ID {
				t.Fatalf("asignación inválida en sorteo %s: %s -> %s", rf.Title, p.Name, recP.Name)
			}
		}
	}

	// 7. Ana in raffle1 sees Beto and raffle1 title (never Carlos/Diana/raffle2)
	req = httptest.NewRequest("GET", "/reveal", nil)
	req.AddCookie(anaR1Cookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "Beto") {
		t.Fatal("Ana del sorteo 1 debería tener asignado a Beto")
	}
	if strings.Contains(body, "Carlos") || strings.Contains(body, "Diana") || strings.Contains(body, "Sorteo Oficina") {
		t.Fatal("la vista de Ana del sorteo 1 no debería mostrar datos del sorteo 2")
	}

	// 8. Admin dashboard for raffle2 shows only raffle2 members
	req = httptest.NewRequest("GET", "/admin?key=clave-secreta-organizador&raffle="+raffle2.ID, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	adminBody := rec.Body.String()
	if !strings.Contains(adminBody, "Sorteo Oficina") || !strings.Contains(adminBody, "Carlos") || !strings.Contains(adminBody, "Diana") {
		t.Fatal("el panel del sorteo 2 debería mostrar sus propios miembros")
	}
	if strings.Contains(adminBody, "Beto") {
		t.Fatal("el panel del sorteo 2 no debería mostrar miembros del sorteo 1")
	}

	// 9. Reset raffle1 leaves raffle2 drawn
	resetForm := url.Values{}
	resetForm.Set("raffle_id", raffle1.ID)
	req = httptest.NewRequest("POST", "/admin/reset-draw?key=clave-secreta-organizador", strings.NewReader(resetForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	r1After, _ := store.GetRaffle(raffle1.ID)
	r2After, _ := store.GetRaffle(raffle2.ID)
	if r1After.Status != models.StatusRegistering || r2After.Status != models.StatusDrawn {
		t.Fatalf("reiniciar sorteo 1 no debió afectar al sorteo 2 (r1=%s, r2=%s)", r1After.Status, r2After.Status)
	}
}


