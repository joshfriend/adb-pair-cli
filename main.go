// adb-pair: pair Android 11+ devices for wireless debugging without Android Studio.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	"golang.org/x/term"
)

const (
	pairingService = "_adb-tls-pairing._tcp"
	connectService = "_adb-tls-connect._tcp"
)

func usage() {
	fmt.Fprint(os.Stderr, `adb-pair - wireless ADB pairing without Android Studio

Usage:
  adb-pair [qr] [flags]          Pair by scanning a QR code (default)
  adb-pair code [CODE] [flags]   Pair with the 6-digit code shown on the device

On the device: Developer options > Wireless debugging >
  "Pair device with QR code"   (qr)
  "Pair device with pairing code"   (code)

Flags:
`)
	flag.PrintDefaults()
}

var (
	flagPNG     = flag.String("png", "", "write QR code PNG to this path (qr mode; default: temp file)")
	flagDisplay = flag.String("display", "auto", "QR terminal output: auto|image|text|none")
	flagTimeout = flag.Duration("timeout", 2*time.Minute, "how long to wait for the device")
	flagTarget  = flag.String("target", "", "code mode: device pairing address ip:port (skip mDNS discovery)")
	flagConnect = flag.Bool("connect", true, "run 'adb connect' after pairing if the device isn't auto-connected")
	flagAdb     = flag.String("adb", "", "path to adb (default: $ADB, $ANDROID_HOME/platform-tools/adb, or PATH)")
)

func main() {
	flag.Usage = usage
	mode := "qr"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		mode, args = args[0], args[1:]
	}
	// Allow a positional code anywhere, e.g. `adb-pair code 123456 --timeout 30s`.
	var positional []string
	for len(args) > 0 {
		flag.CommandLine.Parse(args)
		args = flag.Args()
		if len(args) > 0 {
			positional = append(positional, args[0])
			args = args[1:]
		}
	}

	if mode == "help" {
		usage()
		return
	}
	adb, err := findAdb()
	if err != nil {
		fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *flagTimeout)
	defer cancel()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()

	if *flagTarget == "" || mode == "qr" {
		if err := ensureMDNS(ctx, adb); err != nil {
			fatal(err)
		}
	}
	warnNetwork()

	switch mode {
	case "qr":
		err = runQR(ctx, adb)
	case "code":
		code := ""
		if len(positional) > 0 {
			code = positional[0]
		}
		err = runCode(ctx, adb, code)
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		err = errors.New("timed out waiting for device")
	}
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

func logf(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }

// ---------- QR mode ----------

func runQR(ctx context.Context, adb string) error {
	name := "adb-pair-" + randString("abcdefghijklmnopqrstuvwxyz0123456789", 6)
	pass := randString("0123456789", 6)
	payload := fmt.Sprintf("WIFI:T:ADB;S:%s;P:%s;;", name, pass)

	qr, err := qrcode.New(payload, qrcode.Medium)
	if err != nil {
		return err
	}
	pngPath := *flagPNG
	if pngPath == "" {
		pngPath = filepath.Join(os.TempDir(), name+".png")
	}
	pngPath, _ = filepath.Abs(pngPath)
	png, err := qr.PNG(512)
	if err != nil {
		return err
	}
	if err := os.WriteFile(pngPath, png, 0o644); err != nil {
		return err
	}
	defer func() {
		if *flagPNG == "" {
			os.Remove(pngPath)
		}
	}()

	display := *flagDisplay
	if display == "auto" {
		if why := noVisibleTerminal(); why != "" {
			display = "none"
			logf("No visible terminal (%s): open the QR_PNG file to scan.", why)
		} else if supportsInlineImages() {
			display = "image"
		} else {
			display = "text"
		}
	}
	switch display {
	case "image":
		printInlineImage(png, pngPath)
	case "text":
		fmt.Println(qr.ToSmallString(false))
	}

	// Machine-friendly line for agents/scripts on stdout.
	fmt.Printf("QR_PNG=%s\n", pngPath)
	logf("Scan with: Developer options > Wireless debugging > Pair device with QR code")
	logf("Waiting for device (service %s)...", name)

	svc, err := waitForService(ctx, adb, func(s mdnsService) bool {
		return s.Type == pairingService && s.Instance == name
	}, func(seen []mdnsService) {
		if hasType(seen, pairingService) {
			logf("hint: another device is in pairing mode but not with this QR. Re-scan, or use 'adb-pair code'.")
		}
	})
	if err != nil {
		return err
	}
	return pairAndConnect(ctx, adb, svc.Addr, pass)
}

// ---------- pairing-code mode ----------

var codeRE = regexp.MustCompile(`^\d{6}$`)

func runCode(ctx context.Context, adb, code string) error {
	target := *flagTarget
	if target == "" {
		logf("Open: Developer options > Wireless debugging > Pair device with pairing code")
		logf("Searching for devices in pairing mode...")
		svc, err := waitForService(ctx, adb, func(s mdnsService) bool { return s.Type == pairingService }, nil)
		if err != nil {
			return err
		}
		target = svc.Addr
		logf("Found %s at %s", svc.Instance, target)
	} else if err := checkReachable(target); err != nil {
		return err
	}
	if code == "" {
		if !isTTY(os.Stdin) {
			return errors.New("no pairing code given (pass it as an argument: adb-pair code 123456)")
		}
		fmt.Fprint(os.Stderr, "Enter 6-digit pairing code: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		code = strings.TrimSpace(line)
	}
	if !codeRE.MatchString(code) {
		return fmt.Errorf("pairing code must be 6 digits, got %q", code)
	}
	return pairAndConnect(ctx, adb, target, code)
}

// ---------- adb ----------

type mdnsService struct{ Instance, Type, Addr string }

func mdnsServices(ctx context.Context, adb string) ([]mdnsService, error) {
	out, err := exec.CommandContext(ctx, adb, "mdns", "services").Output()
	if err != nil {
		return nil, fmt.Errorf("adb mdns services: %w", err)
	}
	var svcs []mdnsService
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || !strings.HasPrefix(f[len(f)-2], "_adb") {
			continue
		}
		svcs = append(svcs, mdnsService{
			Instance: strings.Join(f[:len(f)-2], " "),
			Type:     strings.TrimSuffix(f[len(f)-2], "."),
			Addr:     f[len(f)-1],
		})
	}
	return svcs, nil
}

const slowAfter = 20 * time.Second

// waitForService polls the adb server's mDNS view. If nothing matches after
// slowAfter, it prints network diagnostics once (plus an optional mode-specific hint).
func waitForService(ctx context.Context, adb string, match func(mdnsService) bool, hint func([]mdnsService)) (mdnsService, error) {
	start := time.Now()
	warned := false
	for {
		if !warned && time.Since(start) > slowAfter {
			warned = true
			svcs, _ := mdnsServices(ctx, adb)
			diagnoseSlow(svcs)
			if hint != nil {
				hint(svcs)
			}
		}
		svcs, err := mdnsServices(ctx, adb)
		if err != nil && ctx.Err() == nil {
			return mdnsService{}, err
		}
		for _, s := range svcs {
			if match(s) {
				return s, nil
			}
		}
		select {
		case <-ctx.Done():
			return mdnsService{}, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func pairAndConnect(ctx context.Context, adb, addr, code string) error {
	logf("Pairing with %s...", addr)
	pctx, pcancel := context.WithTimeout(ctx, 30*time.Second)
	out, err := exec.CommandContext(pctx, adb, "pair", addr, code).CombinedOutput()
	pcancel()
	msg := strings.TrimSpace(string(out))
	if pctx.Err() == context.DeadlineExceeded {
		msg = "adb pair timed out"
	}
	if err != nil || !strings.Contains(msg, "Successfully paired") {
		return fmt.Errorf("pairing failed: %s%s", msg, explainPairError(msg))
	}
	logf("%s", msg)
	if !*flagConnect {
		return nil
	}

	// adb usually auto-connects via mDNS after pairing; otherwise connect explicitly.
	host := addr[:strings.LastIndex(addr, ":")]
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	svc, err := waitForService(cctx, adb, func(s mdnsService) bool {
		return s.Type == connectService && strings.HasPrefix(s.Addr, host+":")
	}, nil)
	if err != nil {
		logf("Paired, but the device's connect service didn't show up over mDNS.")
		logf("Run: adb connect %s:<port>  (port is under 'IP address & Port' on the Wireless debugging screen)", host)
		return nil
	}
	for i := 0; i < 5 && !isConnected(adb, svc); i++ {
		out, _ = exec.CommandContext(ctx, adb, "connect", svc.Addr).CombinedOutput()
		time.Sleep(time.Second)
	}
	if !isConnected(adb, svc) {
		logf("Paired, but connect failed: %s", strings.TrimSpace(string(out)))
		logf("hint: check Wireless debugging is still on, then run: adb connect %s", svc.Addr)
		return nil
	}
	logf("Connected to %s", svc.Addr)
	fmt.Printf("DEVICE=%s\n", svc.Addr)
	return nil
}

// isConnected matches either the ip:port serial or the mDNS auto-connect serial
// (adb-<serial>-<id>._adb-tls-connect._tcp).
// ensureMDNS makes sure the adb server's mDNS discovery works. If it doesn't, it
// restarts the server once with the built-in openscreen backend
// (ADB_MDNS_OPENSCREEN=1), which works without the system Bonjour/Avahi daemon.
func ensureMDNS(ctx context.Context, adb string) error {
	exec.CommandContext(ctx, adb, "start-server").Run()
	if mdnsOK(ctx, adb) {
		return nil
	}
	logf("adb mDNS discovery isn't working; restarting adb server with ADB_MDNS_OPENSCREEN=1...")
	exec.CommandContext(ctx, adb, "kill-server").Run()
	cmd := exec.CommandContext(ctx, adb, "start-server")
	cmd.Env = append(os.Environ(), "ADB_MDNS=1", "ADB_MDNS_OPENSCREEN=1")
	cmd.Run()
	if mdnsOK(ctx, adb) {
		return nil
	}
	return errors.New("adb mDNS discovery is unavailable (adb mdns check failed). Update platform-tools (31+), " +
		"or skip discovery: adb-pair code CODE --target IP:PORT")
}

func mdnsOK(ctx context.Context, adb string) bool {
	out, err := exec.CommandContext(ctx, adb, "mdns", "check").CombinedOutput()
	return err == nil && strings.Contains(string(out), "mdns daemon version")
}

// warnNetwork does cheap up-front checks: any LAN IPv4 at all, and active VPN tunnels.
func warnNetwork() {
	lan, vpn := localInterfaces()
	if len(lan) == 0 {
		logf("warning: no LAN IPv4 address found; the computer and phone must be on the same network")
	}
	if len(vpn) > 0 {
		logf("warning: VPN interface active (%s); VPNs often block mDNS/LAN traffic. Disconnect if pairing stalls.", strings.Join(vpn, ", "))
	}
}

func localInterfaces() (lan []*net.IPNet, vpn []string) {
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || ipn.IP.IsLinkLocalUnicast() {
				continue
			}
			if isVPNName(ifc.Name) {
				vpn = append(vpn, ifc.Name)
			} else {
				lan = append(lan, ipn)
			}
		}
	}
	return lan, vpn
}

func isVPNName(n string) bool {
	for _, p := range []string{"utun", "tun", "tap", "wg", "ppp", "ipsec", "tailscale", "zt"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

// diagnoseSlow explains likely causes when no device has shown up yet.
func diagnoseSlow(seen []mdnsService) {
	logf("Still waiting after %s...", slowAfter)
	if len(seen) == 0 {
		logf("hint: adb sees no Android devices on the network at all. Usual causes:")
		logf("  - phone and computer are on different Wi-Fi networks / bands / VLANs")
		logf("  - guest, public or corporate Wi-Fi with client isolation (blocks mDNS). Use a phone hotspot instead")
		logf("  - a VPN or firewall blocking multicast (UDP 5353)")
		if runtime.GOOS == "darwin" {
			logf("  - macOS Local Network permission is off for your terminal app")
			logf("    (System Settings > Privacy & Security > Local Network)")
		}
		logf("  - Wireless debugging was turned off, or the pairing dialog closed")
		return
	}
	if !hasType(seen, pairingService) {
		logf("hint: mDNS works (adb sees %d device service(s)), but no phone is in pairing mode yet.", len(seen))
		logf("  Make sure the pairing dialog is open on the phone.")
	}
	lan, _ := localInterfaces()
	for _, s := range seen {
		host, _, err := net.SplitHostPort(s.Addr)
		ip := net.ParseIP(host)
		if err != nil || ip == nil {
			continue
		}
		onLAN := false
		for _, n := range lan {
			if n.Contains(ip) {
				onLAN = true
			}
		}
		if !onLAN {
			logf("hint: %s (%s) is on a different subnet than this computer; traffic may be blocked", s.Instance, s.Addr)
		}
	}
}

// checkReachable verifies a --target pairing port accepts TCP connections.
func checkReachable(addr string) error {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return fmt.Errorf("--target must be IP:PORT, got %q", addr)
	}
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return fmt.Errorf("can't reach %s: %v\nhint: the pairing port changes every time the dialog opens; "+
			"make sure the dialog is still open and both devices are on the same network", addr, err)
	}
	c.Close()
	return nil
}

func explainPairError(msg string) string {
	m := strings.ToLower(msg)
	switch {
	case strings.Contains(m, "wrong password"), strings.Contains(m, "protocol fault"):
		return "\nhint: wrong code, or the pairing dialog on the phone was closed or regenerated. Reopen it and try again"
	case strings.Contains(m, "connection refused"):
		return "\nhint: the pairing port is closed. Reopen the pairing dialog (the port changes each time)"
	case strings.Contains(m, "timed out"), strings.Contains(m, "no route"), strings.Contains(m, "unreachable"):
		return "\nhint: the phone isn't reachable from this computer. Check both are on the same network, with no VPN or client isolation"
	}
	return ""
}

func hasType(svcs []mdnsService, t string) bool {
	for _, s := range svcs {
		if s.Type == t {
			return true
		}
	}
	return false
}

func isConnected(adb string, svc mdnsService) bool {
	out, _ := exec.Command(adb, "devices").Output()
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == "device" && (f[0] == svc.Addr || strings.HasPrefix(f[0], svc.Instance+".")) {
			return true
		}
	}
	return false
}

func findAdb() (string, error) {
	if *flagAdb != "" {
		return *flagAdb, nil
	}
	if p := os.Getenv("ADB"); p != "" {
		return p, nil
	}
	for _, env := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if d := os.Getenv(env); d != "" {
			if p := filepath.Join(d, "platform-tools", "adb"); fileExists(p) {
				return p, nil
			}
		}
	}
	if p, err := exec.LookPath("adb"); err == nil {
		return p, nil
	}
	if home, _ := os.UserHomeDir(); home != "" {
		if p := filepath.Join(home, "Library", "Android", "sdk", "platform-tools", "adb"); fileExists(p) {
			return p, nil
		}
	}
	return "", errors.New("adb not found; install platform-tools or pass --adb")
}

// ---------- terminal ----------

func supportsInlineImages() bool {
	tp := os.Getenv("TERM_PROGRAM")
	return tp == "iTerm.app" || tp == "WezTerm" || os.Getenv("LC_TERMINAL") == "iTerm2"
}

// printInlineImage uses the iTerm2 inline image protocol (OSC 1337), with tmux passthrough.
func printInlineImage(png []byte, name string) {
	seq := fmt.Sprintf("\x1b]1337;File=name=%s;size=%d;inline=1;width=30;preserveAspectRatio=1:%s\a",
		base64.StdEncoding.EncodeToString([]byte(filepath.Base(name))), len(png),
		base64.StdEncoding.EncodeToString(png))
	if os.Getenv("TMUX") != "" {
		seq = "\x1bPtmux;" + strings.ReplaceAll(seq, "\x1b", "\x1b\x1b") + "\x1b\\"
	}
	fmt.Println(seq)
}

// agentEnvVars are set by AI coding agents in the shells they run.
// Agents may allocate a PTY the user never sees, so the TTY check alone isn't enough.
var agentEnvVars = []string{
	"AI_AGENT",                 // emerging convention (GitHub Copilot sets it)
	"COPILOT_AGENT_SESSION_ID", // GitHub Copilot
	"CLAUDECODE",               // Claude Code
	"CODEX_SANDBOX",            // OpenAI Codex CLI
	"GEMINI_CLI",               // Gemini CLI
	"CURSOR_AGENT",             // Cursor agent
}

// noVisibleTerminal returns why the QR shouldn't be drawn in the terminal, or "" if it should.
func noVisibleTerminal() string {
	for _, v := range agentEnvVars {
		if os.Getenv(v) != "" {
			return "running under an agent, $" + v + " is set"
		}
	}
	if !isTTY(os.Stdout) {
		return "stdout is not a terminal"
	}
	if os.Getenv("TERM") == "dumb" {
		return "TERM=dumb"
	}
	return ""
}

func isTTY(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func randString(alphabet string, n int) string {
	b := make([]byte, n)
	for i := range b {
		x, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		b[i] = alphabet[x.Int64()]
	}
	return string(b)
}
