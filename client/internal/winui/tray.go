//go:build windows

// Package winui ist die Windows-Oberfläche: Tray-Icon mit Menü,
// Benachrichtigungen (unter Windows 10/11 als native Toasts), Autostart,
// Einzelinstanz und Erkennung von Standby/Ruhezustand.
package winui

import (
	"errors"
	"fmt"
	"image/color"
	"log/slog"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/allgrinder/melder/client/internal/app"
	"github.com/allgrinder/melder/client/internal/config"
	"github.com/allgrinder/melder/client/internal/icon"
	"github.com/allgrinder/melder/client/internal/sseclient"
)

const (
	wmTrayCallback = wmApp + 1 // Ereignisse vom Tray-Icon
	wmWake         = wmApp + 2 // Arbeit aus anderen Goroutinen liegt an

	trayID       = 1
	balloonTimer = 1

	idStatus    = 1
	idAutostart = 10
	idReconnect = 11
	idConfig    = 12
	idLog       = 13
	idQuit      = 14
	idRecent    = 100 // + Index

	// Werden mehr Meldungen auf einmal nachgeliefert, gibt es eine Sammelmeldung.
	maxSingleReplay = 3
)

// Tray ist die Oberfläche. Es gibt genau eine Instanz pro Prozess.
type Tray struct {
	App        *app.App
	Log        *slog.Logger
	ConfigPath string
	LogPath    string

	hwnd           windows.HWND
	taskbarCreated uint32
	icons          map[color.RGBA]windows.Handle
	balloonIcon    windows.Handle
	curColor       color.RGBA

	mu      sync.Mutex
	pending []func() // aus anderen Goroutinen, im UI-Thread auszuführen

	queue     []notification // wartende Benachrichtigungen
	showing   *notification  // aktuell angezeigte
	lastShown *notification  // zuletzt angezeigte (für Klick aus dem Info-Center)
}

type notification struct {
	title, text string
	flags       uint32
	msg         *config.Message // für Klick: ganze Meldung zeigen
}

var current *Tray // für die Fensterprozedur

// Run erzeugt Fenster und Tray-Icon und verarbeitet Nachrichten bis "Beenden".
// Muss im Haupt-Thread laufen.
func (t *Tray) Run() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if current != nil {
		return errors.New("Tray läuft bereits")
	}
	current = t
	t.icons = make(map[color.RGBA]windows.Handle)

	inst, err := getModuleHandle()
	if err != nil {
		return err
	}
	className := utf16("MelderTrayWindow")
	wc := wndClassEx{
		WndProc:   windows.NewCallback(wndProc),
		Instance:  inst,
		ClassName: className,
	}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if r, _, err := pRegisterClassExW.Call(ptr(&wc)); r == 0 {
		return fmt.Errorf("RegisterClassEx: %w", err)
	}
	// Ein normales (unsichtbares) Fenster statt HWND_MESSAGE: nur so kommen
	// Broadcasts wie WM_POWERBROADCAST und "TaskbarCreated" an.
	h, _, err := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(utf16("Melder"))),
		0, 0, 0, 0, 0, 0, 0, uintptr(inst), 0)
	if h == 0 {
		return fmt.Errorf("CreateWindowEx: %w", err)
	}
	t.hwnd = windows.HWND(h)
	r, _, _ := pRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(utf16("TaskbarCreated"))))
	t.taskbarCreated = uint32(r)

	if err := t.addIcon(); err != nil {
		return err
	}
	t.refresh()
	t.runPending() // Aufträge, die vor dem Fenster eingetroffen sind

	var m msgT
	for {
		r, _, err := pGetMessageW.Call(ptr(&m), 0, 0, 0)
		switch int32(r) {
		case -1:
			return fmt.Errorf("GetMessage: %w", err)
		case 0:
			t.cleanup()
			return nil
		}
		pTranslateMessage.Call(ptr(&m))
		pDispatchMessageW.Call(ptr(&m))
	}
}

// ---- app.UI (aus beliebigen Goroutinen) ----

// StatusChanged aktualisiert Icon und Tooltip.
func (t *Tray) StatusChanged() { t.post(t.refresh) }

// ShowMessages zeigt neue Meldungen als Benachrichtigung.
func (t *Tray) ShowMessages(msgs []config.Message, replay bool) {
	t.post(func() {
		if replay && len(msgs) > maxSingleReplay {
			last := msgs[len(msgs)-1]
			t.enqueue(notification{
				title: fmt.Sprintf("%d verpasste Meldungen", len(msgs)),
				text:  "Neueste: " + last.Title + "\nAlle unter „Letzte Meldungen“ im Tray-Menü.",
				flags: niifUser | niifLargeIcon,
				msg:   &last,
			})
			return
		}
		for i := range msgs {
			m := msgs[i]
			t.enqueue(notification{title: m.Title, text: bodyOrDefault(m), flags: flagsFor(m.Priority), msg: &m})
		}
	})
}

// ShowInfo zeigt einen Hinweis als Benachrichtigung.
func (t *Tray) ShowInfo(title, text string) {
	t.post(func() { t.enqueue(notification{title: title, text: text, flags: niifInfo}) })
}

// Quit beendet die Nachrichtenschleife.
func (t *Tray) Quit() { t.post(func() { pDestroyWindow.Call(uintptr(t.hwnd)) }) }

func (t *Tray) post(fn func()) {
	t.mu.Lock()
	t.pending = append(t.pending, fn)
	hwnd := t.hwnd
	t.mu.Unlock()
	if hwnd != 0 {
		pPostMessageW.Call(uintptr(hwnd), wmWake, 0, 0)
	}
}

func (t *Tray) runPending() {
	t.mu.Lock()
	fns := t.pending
	t.pending = nil
	t.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

func bodyOrDefault(m config.Message) string {
	if m.Body != "" {
		return m.Body
	}
	return " " // Windows zeigt Benachrichtigungen ohne Text nicht an
}

func flagsFor(priority string) uint32 {
	switch priority {
	case "high":
		return niifWarning | niifLargeIcon
	case "low":
		return niifUser | niifLargeIcon | niifNoSound | niifRespectQuietTime
	}
	return niifUser | niifLargeIcon
}

// ---- Fensterprozedur (UI-Thread) ----

func wndProc(hwnd windows.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	t := current
	if t == nil || t.hwnd == 0 {
		r, _, _ := pDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
		return r
	}
	switch msg {
	case wmWake:
		t.runPending()
		return 0
	case wmTrayCallback:
		switch uint32(lParam & 0xFFFF) {
		case wmContextMenu, ninSelect, ninKeySelect: // Version 4: Rechts-/Linksklick, Tastatur
			t.showMenu()
		case ninBalloonUserClick:
			if t.lastShown != nil && t.lastShown.msg != nil {
				showMessageBox(*t.lastShown.msg)
			}
			t.nextBalloon()
		case ninBalloonTimeout, ninBalloonHide:
			t.nextBalloon()
		}
		return 0
	case wmTimer:
		if wParam == balloonTimer {
			t.nextBalloon()
		}
		return 0
	case wmPowerBroadcast:
		switch wParam {
		case pbtAPMResumeAutomatic, pbtAPMResumeSuspend:
			t.Log.Info("Aufgewacht aus Standby/Ruhezustand – verbinde neu")
			go func() {
				time.Sleep(3 * time.Second) // Netzwerk braucht einen Moment
				t.App.Reconnect()
			}()
		case pbtAPMSuspend:
			t.Log.Info("Wechsel in Standby/Ruhezustand")
		}
		return 1
	case wmClose:
		pDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmDestroy:
		t.removeIcon()
		pPostQuitMessage.Call(0)
		return 0
	}
	if msg == t.taskbarCreated && msg != 0 {
		// Explorer wurde neu gestartet: Icon erneut anlegen.
		t.addIcon()
		t.refresh()
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return r
}

// ---- Tray-Icon ----

func (t *Tray) nid() notifyIconData {
	n := notifyIconData{HWnd: t.hwnd, ID: trayID}
	n.CbSize = uint32(unsafe.Sizeof(n))
	return n
}

func (t *Tray) addIcon() error {
	n := t.nid()
	n.Flags = nifMessage | nifIcon | nifTip | nifShowTip
	n.CallbackMessage = wmTrayCallback
	n.Icon = t.iconFor(icon.Gray)
	copyUTF16(n.Tip[:], "Melder")
	if !shellNotify(nimAdd, &n) {
		// Kann direkt nach der Anmeldung fehlschlagen, wenn die Taskleiste
		// noch nicht bereit ist; "TaskbarCreated" holt es nach.
		t.Log.Warn("Tray-Icon konnte (noch) nicht angelegt werden")
		return nil
	}
	n.Version = notifyIconVersion4
	shellNotify(nimSetVersion, &n)
	return nil
}

func (t *Tray) removeIcon() {
	n := t.nid()
	shellNotify(nimDelete, &n)
}

func (t *Tray) refresh() {
	st := t.App.Status()
	c := colorFor(st)
	n := t.nid()
	n.Flags = nifIcon | nifTip | nifShowTip
	n.Icon = t.iconFor(c)
	tip := "Melder – " + st.Text()
	copyUTF16(n.Tip[:], tip)
	shellNotify(nimModify, &n)
	t.curColor = c
}

func colorFor(st app.Status) color.RGBA {
	switch {
	case st.ConfigErr != nil, st.State == sseclient.Unauthorized:
		return icon.Red
	case st.State == sseclient.Connected:
		return icon.Green
	case st.State == sseclient.Connecting:
		return icon.Amber
	}
	return icon.Gray
}

func (t *Tray) iconFor(c color.RGBA) windows.Handle {
	if h, ok := t.icons[c]; ok {
		return h
	}
	size, _, _ := pGetSystemMetrics.Call(smCxSmIcon)
	h, err := createIcon(int(size), c)
	if err != nil {
		t.Log.Error("Icon erzeugen", "err", err)
		return 0
	}
	t.icons[c] = h
	return h
}

func (t *Tray) cleanup() {
	for _, h := range t.icons {
		pDestroyIcon.Call(uintptr(h))
	}
	if t.balloonIcon != 0 {
		pDestroyIcon.Call(uintptr(t.balloonIcon))
	}
	current = nil
}

// createIcon wandelt das gezeichnete Symbol in ein HICON (32 Bit mit Alpha).
func createIcon(size int, c color.RGBA) (windows.Handle, error) {
	if size < 16 {
		size = 16
	}
	img := icon.Render(size, c)
	bi := bitmapInfoHeader{Width: int32(size), Height: -int32(size), Planes: 1, BitCount: 32}
	bi.Size = uint32(unsafe.Sizeof(bi))
	var bits unsafe.Pointer
	hbmColor, _, err := pCreateDIBSection.Call(0, ptr(&bi), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if hbmColor == 0 {
		return 0, fmt.Errorf("CreateDIBSection: %w", err)
	}
	defer pDeleteObject.Call(hbmColor)
	px := unsafe.Slice((*byte)(bits), size*size*4)
	for i := 0; i < size*size; i++ { // RGBA → BGRA
		px[i*4+0] = img.Pix[i*4+2]
		px[i*4+1] = img.Pix[i*4+1]
		px[i*4+2] = img.Pix[i*4+0]
		px[i*4+3] = img.Pix[i*4+3]
	}
	mask, _, err := pCreateBitmap.Call(uintptr(size), uintptr(size), 1, 1, 0)
	if mask == 0 {
		return 0, fmt.Errorf("CreateBitmap: %w", err)
	}
	defer pDeleteObject.Call(mask)
	ii := iconInfo{FIcon: 1, HbmMask: windows.Handle(mask), HbmColor: windows.Handle(hbmColor)}
	h, _, err := pCreateIconIndirect.Call(ptr(&ii))
	if h == 0 {
		return 0, fmt.Errorf("CreateIconIndirect: %w", err)
	}
	return windows.Handle(h), nil
}

// ---- Benachrichtigungen ----

func (t *Tray) enqueue(n notification) {
	t.queue = append(t.queue, n)
	if t.showing == nil {
		t.nextBalloon()
	}
}

// nextBalloon zeigt die nächste wartende Benachrichtigung. Weiter geht es,
// wenn Windows meldet, dass sie verschwunden ist – spätestens nach 6 s.
func (t *Tray) nextBalloon() {
	pKillTimer.Call(uintptr(t.hwnd), balloonTimer)
	t.showing = nil
	if len(t.queue) == 0 {
		return
	}
	n := t.queue[0]
	t.queue = t.queue[1:]
	t.showing, t.lastShown = &n, &n

	d := t.nid()
	d.Flags = nifInfo
	d.InfoFlags = n.flags
	if n.flags&niifUser != 0 {
		if t.balloonIcon == 0 {
			size, _, _ := pGetSystemMetrics.Call(smCxIcon)
			t.balloonIcon, _ = createIcon(int(size), icon.Blue)
		}
		d.BalloonIcon = t.balloonIcon
	}
	copyUTF16(d.InfoTitle[:], n.title)
	copyUTF16(d.Info[:], n.text)
	if !shellNotify(nimModify, &d) {
		t.Log.Warn("Benachrichtigung konnte nicht angezeigt werden", "title", n.title)
	}
	pSetTimer.Call(uintptr(t.hwnd), balloonTimer, 6000, 0)
}

func showMessageBox(m config.Message) {
	flags := uintptr(mbOK | mbIconInfo | mbTopmost)
	if m.Priority == "high" {
		flags = mbOK | mbIconWarning | mbTopmost
	}
	text := m.Title
	if m.Body != "" {
		text += "\n\n" + m.Body
	}
	if !m.CreatedAt.IsZero() {
		text += "\n\n" + m.CreatedAt.Local().Format("02.01.2006 15:04")
	}
	go MessageBox("Melder", text, flags) // blockiert, daher eigene Goroutine
}

// ---- Menü ----

func (t *Tray) showMenu() {
	st := t.App.Status()
	recent := t.App.Recent()

	menu, _, _ := pCreatePopupMenu.Call()
	defer pDestroyMenu.Call(menu)
	add := func(m uintptr, flags uintptr, id uintptr, text string) {
		pAppendMenuW.Call(m, flags, id, uintptr(unsafe.Pointer(utf16(text))))
	}
	add(menu, mfString|mfGrayed, idStatus, "Status: "+st.Text())
	if d := st.Detail(); d != "" {
		if r := []rune(d); len(r) > 80 {
			d = string(r[:79]) + "…"
		}
		add(menu, mfString|mfGrayed, idStatus, d)
	}
	add(menu, mfSeparator, 0, "")

	sub, _, _ := pCreatePopupMenu.Call() // wird mit dem Hauptmenü zerstört
	if len(recent) == 0 {
		add(sub, mfString|mfGrayed, 0, "(noch keine)")
	}
	for i, m := range recent {
		label := m.CreatedAt.Local().Format("02.01. 15:04") + "   " + m.Title
		if m.Priority == "high" {
			label = "❗ " + label
		}
		if r := []rune(label); len(r) > 70 {
			label = string(r[:69]) + "…"
		}
		add(sub, mfString, uintptr(idRecent+i), escapeAmp(label))
	}
	add(menu, mfPopup, sub, "Letzte Meldungen")
	add(menu, mfSeparator, 0, "")

	flags := uintptr(mfString)
	if AutostartEnabled() {
		flags |= mfChecked
	}
	add(menu, flags, idAutostart, "Autostart")
	add(menu, mfString, idReconnect, "Neu verbinden")
	add(menu, mfString, idConfig, "Konfiguration öffnen")
	add(menu, mfString, idLog, "Logdatei öffnen")
	add(menu, mfSeparator, 0, "")
	add(menu, mfString, idQuit, "Beenden")

	var pt point
	pGetCursorPos.Call(ptr(&pt))
	pSetForegroundWindow.Call(uintptr(t.hwnd)) // sonst schließt das Menü nicht
	cmd, _, _ := pTrackPopupMenu.Call(menu, tpmRightButton|tpmBottomAlign|tpmReturnCmd|tpmNoNotify,
		uintptr(pt.X), uintptr(pt.Y), 0, uintptr(t.hwnd), 0)
	pPostMessageW.Call(uintptr(t.hwnd), wmNull, 0, 0)

	switch {
	case cmd == idAutostart:
		on := !AutostartEnabled()
		if err := SetAutostart(on); err != nil {
			t.Log.Error("Autostart", "err", err)
			go MessageBox("Melder", "Autostart konnte nicht geändert werden:\n"+err.Error(), mbOK|mbIconError)
		} else {
			t.Log.Info("Autostart geändert", "on", on)
		}
	case cmd == idReconnect:
		go t.App.Start() // lädt auch die Konfiguration neu
	case cmd == idConfig:
		OpenInNotepad(t.ConfigPath)
	case cmd == idLog:
		OpenInNotepad(t.LogPath)
	case cmd == idQuit:
		pDestroyWindow.Call(uintptr(t.hwnd))
	case cmd >= idRecent && int(cmd-idRecent) < len(recent):
		showMessageBox(recent[cmd-idRecent])
	}
}

// escapeAmp verhindert, dass "&" im Menü als Tastenkürzel gilt.
func escapeAmp(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r == '&' {
			out = append(out, '&')
		}
		out = append(out, r)
	}
	return string(out)
}

func getModuleHandle() (windows.Handle, error) {
	var h windows.Handle
	err := windows.GetModuleHandleEx(0, nil, &h)
	return h, err
}
