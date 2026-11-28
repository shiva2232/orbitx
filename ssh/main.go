package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"github.com/creack/pty"
	"golang.org/x/crypto/ssh"
)

func main() {
	config := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == "root" && string(pass) == "admin123" {
				return nil, nil
			}
			return nil, fmt.Errorf("password rejected for %q", c.User())
		},
	}

	signer, err := loadOrCreateHostKey("/data/local/tmp/ssh_host_rsa_key")
	if err != nil {
		log.Fatalf("Failed to load or create host key: %v", err)
	}
	config.AddHostKey(signer)

	listener, err := net.Listen("tcp", "0.0.0.0:2222")
	if err != nil {
		log.Fatalf("Failed to listen on 2222: %v", err)
	}
	log.Println("Listening on 0.0.0.0:2222...")

	for {
		nConn, err := listener.Accept()
		if err != nil {
			continue
		}
		go handleConn(nConn, config)
	}
}

func loadOrCreateHostKey(path string) (ssh.Signer, error) {
	if keyBytes, err := os.ReadFile(path); err == nil {
		if block, _ := pem.Decode(keyBytes); block != nil {
			if priv, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
				return ssh.NewSignerFromKey(priv)
			}
		}
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	_ = os.WriteFile(path, pemBytes, 0600)
	return ssh.NewSignerFromKey(key)
}

func handleConn(nConn net.Conn, config *ssh.ServerConfig) {
	conn, chans, reqs, err := ssh.NewServerConn(nConn, config)
	if err != nil {
		log.Printf("SSH handshake failed: %v", err)
		return
	}
	defer conn.Close()

	go ssh.DiscardRequests(reqs)

	for newChannel := range chans {
		if newChannel.ChannelType() != "session" {
			newChannel.Reject(ssh.UnknownChannelType, "unknown channel type")
			continue
		}

		channel, requests, err := newChannel.Accept()
		if err != nil {
			continue
		}

		go func() {
			defer channel.Close()

			var wantPTY bool
			var winsize pty.Winsize

			for req := range requests {
				switch req.Type {

				case "pty-req":
					if wantPTY {
						req.Reply(false, nil)
						continue
					}

					// Minimum payload:
					// uint32 terminal-name length
					// terminal-name bytes
					// uint32 columns
					// uint32 rows
					// uint32 pixel width
					// uint32 pixel height
					// terminal modes (at least one byte: TTY_OP_END)
					if len(req.Payload) < 17 {
						log.Printf("PTY request rejected: payload too short (%d)", len(req.Payload))
						req.Reply(false, nil)
						continue
					}

					termLen := binary.BigEndian.Uint32(req.Payload[:4])

					if uint64(termLen)+17 > uint64(len(req.Payload)) {
						log.Printf("PTY request rejected: invalid terminal length=%d payload=%d",
							termLen, len(req.Payload))
						req.Reply(false, nil)
						continue
					}

					offset := int(termLen) + 4

					cols := binary.BigEndian.Uint32(req.Payload[offset : offset+4])
					rows := binary.BigEndian.Uint32(req.Payload[offset+4 : offset+8])
					pixelWidth := binary.BigEndian.Uint32(req.Payload[offset+8 : offset+12])
					pixelHeight := binary.BigEndian.Uint32(req.Payload[offset+12 : offset+16])

					if cols == 0 {
						cols = 80
					}

					if rows == 0 {
						rows = 24
					}

					winsize = pty.Winsize{
						Cols: uint16(cols),
						Rows: uint16(rows),
						X:    uint16(pixelWidth),
						Y:    uint16(pixelHeight),
					}

					wantPTY = true

					log.Printf(
						"PTY request accepted: terminal=%q cols=%d rows=%d pixelWidth=%d pixelHeight=%d",
						string(req.Payload[4:offset]),
						cols, rows, pixelWidth, pixelHeight,
					)

					if err := req.Reply(true, nil); err != nil {
						log.Printf("PTY request reply failed: %v", err)
						return
					}

				case "window-change":
					if len(req.Payload) >= 8 {
						winsize.Cols = uint16(binary.BigEndian.Uint32(req.Payload[:4]))
						winsize.Rows = uint16(binary.BigEndian.Uint32(req.Payload[4:8]))
					}
				case "shell":
					log.Printf("SSH shell request: wantPTY=%v", wantPTY)

					cmd := exec.Command("/system/bin/sh")
					cmd.Env = append(os.Environ(),
						"HOME=/data/local/tmp",
						"TERM=xterm",
					)

					if wantPTY {
						ptmx, err := pty.StartWithSize(cmd, &winsize)
						if err != nil {
							log.Printf("PTY shell start failed: %v", err)
							req.Reply(false, nil)
							return
						}

						if err := req.Reply(true, nil); err != nil {
							log.Printf("PTY shell reply failed: %v", err)
							ptmx.Close()
							_ = cmd.Process.Kill()
							_ = cmd.Wait()
							return
						}

						log.Printf("PTY shell started: pid=%d", cmd.Process.Pid)

						go func() {
							_, _ = io.Copy(ptmx, channel)
							_ = ptmx.Close()
						}()

						_, _ = io.Copy(channel, ptmx)

						_ = ptmx.Close()
						_ = cmd.Wait()
						return
					}

					stdin, err := cmd.StdinPipe()
					if err != nil {
						log.Printf("Shell stdin failed: %v", err)
						req.Reply(false, nil)
						return
					}

					stdout, err := cmd.StdoutPipe()
					if err != nil {
						log.Printf("Shell stdout failed: %v", err)
						req.Reply(false, nil)
						return
					}

					cmd.Stderr = cmd.Stdout

					if err := cmd.Start(); err != nil {
						log.Printf("Shell start failed: %v", err)
						req.Reply(false, nil)
						return
					}

					if err := req.Reply(true, nil); err != nil {
						log.Printf("Shell reply failed: %v", err)
						_ = cmd.Process.Kill()
						_ = cmd.Wait()
						return
					}

					log.Printf("Non-PTY shell started: pid=%d", cmd.Process.Pid)

					go func() {
						_, _ = io.Copy(stdin, channel)
						_ = stdin.Close()
					}()

					_, _ = io.Copy(channel, stdout)
					_ = cmd.Wait()
					return

				case "exec":
					var payload struct {
						Command string
					}

					if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
						req.Reply(false, nil)
						continue
					}

					if err := req.Reply(true, nil); err != nil {
						return
					}

					cmd := exec.Command(
						"/system/bin/sh",
						"-c",
						payload.Command,
					)

					cmd.Env = append(os.Environ(), "HOME=/data/local/tmp")

					out, runErr := cmd.CombinedOutput()

					if len(out) > 0 {
						_, _ = channel.Write(out)
					}

					status := uint32(0)
					if runErr != nil {
						status = 1
						log.Printf("SSH exec failed: %v command=%q output=%q",
							runErr, payload.Command, string(out))
					}

					_, _ = channel.SendRequest(
						"exit-status",
						false,
						ssh.Marshal(&struct {
							Status uint32
						}{status}),
					)
					return

				default:
					req.Reply(false, nil)
				}
			}
		}()

	}
}

func parseDims(b []byte) (uint32, uint32) {
	w := binary.BigEndian.Uint32(b[0:4])
	h := binary.BigEndian.Uint32(b[4:8])
	return w, h
}

func shellPath() string {
	if _, err := os.Stat("/system/bin/sh"); err == nil {
		return "/system/bin/sh"
	}
	return "/bin/sh"
}

func setWinsize(fd uintptr, w, h uint32) {
	ws := &struct{ Row, Col, Xpixel, Ypixel uint16 }{Col: uint16(w), Row: uint16(h)}
	syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TIOCSWINSZ), uintptr(unsafe.Pointer(ws)))
}
