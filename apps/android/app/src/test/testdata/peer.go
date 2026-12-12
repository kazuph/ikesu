// Local WebSocket peer for Android JVM tests, using the production Go bridge's Noise responder.
package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/coder/websocket"
	"github.com/kazuph/ikesu/internal/bridge/android"
)

func main() {
	key, err := android.GenerateStaticKeyPair()
	if err != nil {
		panic(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	fmt.Println(ln.Addr(), hex.EncodeToString(key.PublicKey))
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		_, first, err := ws.Read(ctx)
		if err != nil {
			return
		}
		switch r.URL.Path {
		case "/restart":
			ws.Close(websocket.StatusServiceRestart, "restarting")
			return
		case "/silent":
			ws.Read(ctx)
			return
		}
		pc := android.NewNoiseResponder(key, make([]byte, 32), nil)
		phone, err := pc.ReceiveFirst(first)
		if err != nil {
			return
		}
		reply, err := pc.Reply()
		if err != nil || ws.Write(ctx, websocket.MessageBinary, reply) != nil {
			return
		}
		send := func(plain []byte) bool {
			ct, err := pc.Encrypt(plain)
			return err == nil && ws.Write(ctx, websocket.MessageBinary, ct) == nil
		}
		if r.URL.Path == "/echo" {
			if !send(append(pc.Hash(), phone...)) {
				return
			}
		}
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			plain, err := pc.Decrypt(data)
			if err != nil {
				ws.Close(websocket.StatusPolicyViolation, "rejected")
				return
			}
			switch r.URL.Path {
			case "/echo":
				slices.Reverse(plain)
				if !send(plain) {
					return
				}
			case "/answer-error":
				if !send([]byte("\x00" + `{"type":"error","sequence":"answer"}`)) {
					return
				}
			case "/operate":
				if !send([]byte("\x00" + `{"type":"operate_ok"}`)) {
					return
				}
			}
		}
	}))
	// Gradle closes stdin even if a test fails. Do not leave go run's child alive.
	io.Copy(io.Discard, os.Stdin)
}
