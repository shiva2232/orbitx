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
_, chans, reqs, err := ssh.NewServerConn(nConn, config)
if err != nil {
return
}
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

go func(in <-chan *ssh.Request) {
var shell *exec.Cmd
var ptmx *os.File

for req := range in {
switch req.Type {
case "pty-req":
if len(req.Payload) >= 4 {
termLen := binary.BigEndian.Uint32(req.Payload[:4])
if uint32(len(req.Payload)) >= termLen+12 {
w, h := parseDims(req.Payload[termLen+4:])
shell = exec.Command("/system/bin/sh")
shell.Env = append(os.Environ(), "TERM=xterm", "HOME=/data/local/tmp")
var err error
ptmx, err = pty.Start(shell)
if err == nil {
setWinsize(ptmx.Fd(), w, h)
go io.Copy(channel, ptmx)
go io.Copy(ptmx, channel)
}
req.Reply(err == nil, nil)
continue
}
}
req.Reply(false, nil)

case "window-change":
if ptmx != nil && len(req.Payload) >= 8 {
w, h := parseDims(req.Payload)
setWinsize(ptmx.Fd(), w, h)
}

case "shell":
if shell == nil {
shell = exec.Command("/system/bin/sh")
shell.Env = append(os.Environ(), "HOME=/data/local/tmp")
stdin, _ := shell.StdinPipe()
stdout, _ := shell.StdoutPipe()
shell.Stderr = shell.Stdout
shell.Start()
go io.Copy(stdin, channel)
go io.Copy(channel, stdout)
}
req.Reply(true, nil)

case "exec":
if len(req.Payload) >= 4 {
cmdStr := string(req.Payload[4:])
cmd := exec.Command("/system/bin/sh", "-c", cmdStr)
cmd.Env = append(os.Environ(), "HOME=/data/local/tmp")
out, err := cmd.CombinedOutput()
channel.Write(out)
status := uint32(0)
if err != nil {
status = 1
}
channel.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{status}))
}
channel.Close()
req.Reply(true, nil)
}
}
}(requests)
}
}

func parseDims(b []byte) (uint32, uint32) {
w := binary.BigEndian.Uint32(b[0:4])
h := binary.BigEndian.Uint32(b[4:8])
return w, h
}

func setWinsize(fd uintptr, w, h uint32) {
ws := &struct{ Row, Col, Xpixel, Ypixel uint16 }{Col: uint16(w), Row: uint16(h)}
syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TIOCSWINSZ), uintptr(unsafe.Pointer(ws)))
}
