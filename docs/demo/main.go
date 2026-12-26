// Generates docs/demo.cast, a scripted asciinema recording of adb-pair with fake data.
//
//	go run ./docs/demo > docs/demo.cast
//	agg --theme monokai docs/demo.cast docs/demo.gif
package main

import (
	"encoding/json"
	"fmt"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

const (
	green  = "\x1b[32m"
	dim    = "\x1b[2m"
	yellow = "\x1b[33m"
	reset  = "\x1b[0m"
	prompt = "$ "
)

var t float64

func emit(delay float64, s string) {
	t += delay
	b, _ := json.Marshal([]any{t, "o", s})
	fmt.Println(string(b))
}

func typeCmd(cmd string) {
	for _, c := range cmd {
		emit(0.07, string(c))
	}
	emit(0.4, "\r\n")
}

func line(delay float64, s string) { emit(delay, s+"\r\n") }

func main() {
	fmt.Println(`{"version": 2, "width": 80, "height": 29, "title": "adb-pair (demo data)"}`)

	emit(0.5, prompt)
	typeCmd("./adb-pair")

	qr, _ := qrcode.New("WIFI:T:ADB;S:adb-pair-demo42;P:000000;;", qrcode.Medium)
	qrText := strings.TrimRight(qr.ToSmallString(false), "\n")
	emit(0.3, strings.ReplaceAll(qrText, "\n", "\r\n")+"\r\n")
	line(0.1, "QR_PNG=/var/folders/7q/demo/T/adb-pair-demo42.png")
	line(0.1, dim+"Scan with: Developer options > Wireless debugging > Pair device with QR code"+reset)
	line(0.1, dim+"Waiting for device (service adb-pair-demo42)..."+reset)
	line(3.0, "Pairing with 192.168.0.42:37215...")
	line(0.9, green+"Successfully paired to 192.168.0.42:37215 [guid=adb-1A2B3C4D5E-AbCdEf]"+reset)
	line(0.5, green+"Connected to 192.168.0.42:41879"+reset)
	line(0.05, yellow+"DEVICE=192.168.0.42:41879"+reset)
	emit(0.3, prompt)
	emit(3.0, "")
}
