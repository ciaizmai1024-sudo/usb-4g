// Experimental LAN-only SIP/PCMU echo prototype. No real telephony backend.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

type gateway struct {
	bind            net.IP
	allowed         *net.IPNet
	auth            *authenticator
	server          *sipgo.Server
	dialogs         *sipgo.DialogServerCache
	mu              sync.Mutex
	busy            bool
	registeredIP    net.IP
	registeredUntil time.Time
}

func source(req *sip.Request) net.IP {
	h, _, e := net.SplitHostPort(req.Source())
	if e != nil {
		return nil
	}
	return net.ParseIP(h).To4()
}
func (g *gateway) permit(req *sip.Request, tx sip.ServerTransaction) net.IP {
	ip := source(req)
	if ip == nil || !g.allowed.Contains(ip) {
		_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Forbidden", nil))
		return nil
	}
	return ip
}
func (g *gateway) reserve() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.busy {
		return false
	}
	g.busy = true
	return true
}
func (g *gateway) release() { g.mu.Lock(); g.busy = false; g.mu.Unlock() }
func (g *gateway) register(req *sip.Request, tx sip.ServerTransaction) {
	ip := g.permit(req, tx)
	if ip == nil {
		return
	}
	if !g.auth.require(req, tx, ip) {
		log.Printf("REGISTER: authentication challenge or failure")
		return
	}
	if req.To() == nil || req.To().Address.User != g.auth.user || req.Contact() == nil {
		log.Printf("REGISTER rejected: unexpected account or missing contact")
		_ = tx.Respond(sip.NewResponseFromRequest(req, 400, "Bad Request", nil))
		return
	}
	expiry := 300
	if h := req.GetHeader("Expires"); h != nil && strings.TrimSpace(h.Value()) == "0" {
		expiry = 0
	}
	g.mu.Lock()
	g.registeredIP = append(net.IP(nil), ip...)
	g.registeredUntil = time.Now().Add(time.Duration(expiry) * time.Second)
	g.mu.Unlock()
	log.Printf("REGISTER accepted; expires=%d", expiry)
	res := sip.NewResponseFromRequest(req, 200, "OK", nil)
	res.AppendHeader(sip.HeaderClone(req.Contact()))
	res.AppendHeader(sip.NewHeader("Expires", fmt.Sprint(expiry)))
	_ = tx.Respond(res)
}
func (g *gateway) invite(req *sip.Request, tx sip.ServerTransaction) {
	ip := g.permit(req, tx)
	if ip == nil {
		log.Printf("INVITE rejected: source outside allowed network")
		return
	}
	if !g.auth.require(req, tx, ip) {
		log.Printf("INVITE: authentication challenge or failure")
		return
	}
	if req.Recipient.User != "echo" && req.Recipient.User != "600" {
		log.Printf("INVITE rejected: destination is not echo")
		_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Real Calls Disabled", nil))
		return
	}
	g.mu.Lock()
	registered := time.Now().Before(g.registeredUntil) && ip.Equal(g.registeredIP)
	g.mu.Unlock()
	if !registered {
		log.Printf("INVITE rejected: registration missing or expired")
		_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Registration Required", nil))
		return
	}
	peer, err := parseOffer(req.Body(), ip)
	if err != nil {
		log.Printf("INVITE rejected: SDP %v", err)
		_ = tx.Respond(sip.NewResponseFromRequest(req, 488, "Not Acceptable Here", nil))
		return
	}
	if !g.reserve() {
		log.Printf("INVITE rejected: line busy")
		_ = tx.Respond(sip.NewResponseFromRequest(req, 486, "Busy Here", nil))
		return
	}
	defer g.release()
	dlg, err := g.dialogs.ReadInvite(req, tx)
	if err != nil {
		_ = tx.Respond(sip.NewResponseFromRequest(req, 400, "Bad Request", nil))
		return
	}
	defer dlg.Close()
	_ = dlg.Respond(100, "Trying", nil)
	ctx, cancel := context.WithCancel(dlg.Context())
	defer cancel()
	media, err := startMedia(ctx, g.bind, peer, newEcho())
	if err != nil {
		_ = dlg.Respond(500, "Media Error", nil)
		return
	}
	defer media.close()
	if err = dlg.RespondSDP(answerSDP(g.bind, media.conn.LocalAddr().(*net.UDPAddr).Port)); err != nil {
		log.Printf("INVITE failed while awaiting ACK: %v", err)
		return
	}
	log.Printf("echo call connected")
	defer log.Printf("echo call ended")
	// Dialog remains active until BYE, CANCEL, server shutdown or test limit.
	timeout := time.NewTimer(2 * time.Minute)
	defer timeout.Stop()
	select {
	case <-ctx.Done():
	case <-timeout.C:
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = dlg.Bye(c)
		cancel()
	}
}
func (g *gateway) dialogSource(req *sip.Request) bool {
	dlg, err := g.dialogs.MatchDialogRequest(req)
	return err == nil && req.Source() == dlg.InviteRequest.Source()
}
func (g *gateway) ack(req *sip.Request, tx sip.ServerTransaction) {
	if ip := source(req); ip != nil && g.allowed.Contains(ip) && g.dialogSource(req) {
		_ = g.dialogs.ReadAck(req, tx)
	}
}
func (g *gateway) bye(req *sip.Request, tx sip.ServerTransaction) {
	ip := g.permit(req, tx)
	if ip == nil {
		return
	}
	if !g.dialogSource(req) || g.dialogs.ReadBye(req, tx) != nil {
		_ = tx.Respond(sip.NewResponseFromRequest(req, 481, "Call Does Not Exist", nil))
	}
}
func (g *gateway) options(req *sip.Request, tx sip.ServerTransaction) {
	ip := g.permit(req, tx)
	if ip == nil {
		return
	}
	if !g.auth.require(req, tx, ip) {
		return
	}
	_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
}

func readSecret(path string) (string, error) {
	i, e := os.Lstat(path)
	if e != nil {
		return "", e
	}
	if !i.Mode().IsRegular() || i.Mode().Perm()&0077 != 0 {
		return "", errors.New("password file must be regular and mode 0600 or stricter")
	}
	b, e := os.ReadFile(path)
	if e != nil {
		return "", e
	}
	return strings.TrimSpace(string(b)), nil
}
func main() {
	bind := flag.String("bind", "127.0.0.1", "explicit local IPv4 address, no wildcard")
	cidr := flag.String("allow", "127.0.0.0/8", "allowed SIP client subnet")
	port := flag.Int("port", 5060, "SIP UDP port")
	user := flag.String("user", "usb4g", "SIP username")
	secretFile := flag.String("password-file", "", "mode 0600 file; required")
	backend := flag.String("backend", "echo", "only echo simulation is currently supported")
	flag.Parse()
	if *backend != "echo" {
		log.Fatal("real modem backend is not implemented; refusing to run")
	}
	ip := net.ParseIP(*bind).To4()
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() {
		log.Fatal("bind must be explicit unicast IPv4")
	}
	_, network, err := net.ParseCIDR(*cidr)
	if err != nil || network.IP.To4() == nil || !network.Contains(ip) {
		log.Fatal("allow subnet must contain bind IPv4")
	}
	ones, _ := network.Mask.Size()
	if ones < 24 && !ip.IsLoopback() {
		log.Fatal("LAN allow subnet must be /24 or narrower")
	}
	if *port < 1024 || *port > 65535 {
		log.Fatal("invalid SIP port")
	}
	secret, err := readSecret(*secretFile)
	if err != nil {
		log.Fatal(err)
	}
	auth, err := newAuth(*user, secret)
	if err != nil {
		log.Fatal(err)
	}
	ua, err := sipgo.NewUA(sipgo.WithUserAgent("usb4g-lan-experimental"))
	if err != nil {
		log.Fatal(err)
	}
	defer ua.Close()
	srv, err := sipgo.NewServer(ua)
	if err != nil {
		log.Fatal(err)
	}
	client, err := sipgo.NewClient(ua, sipgo.WithClientHostname(ip.String()), sipgo.WithClientPort(*port))
	if err != nil {
		log.Fatal(err)
	}
	dialogs := sipgo.NewDialogServerCache(client, sip.ContactHeader{Address: sip.Uri{User: "echo", Host: ip.String(), Port: *port}})
	g := &gateway{bind: ip, allowed: network, auth: auth, server: srv, dialogs: dialogs}
	srv.OnRegister(g.register)
	srv.OnInvite(g.invite)
	srv.OnAck(g.ack)
	srv.OnBye(g.bye)
	srv.OnOptions(g.options)
	srv.OnRequest(sip.PUBLISH, func(req *sip.Request, tx sip.ServerTransaction) {
		if g.permit(req, tx) != nil {
			_ = tx.Respond(sip.NewResponseFromRequest(req, 405, "Method Not Allowed", nil))
		}
	})
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	addr := net.JoinHostPort(ip.String(), fmt.Sprint(*port))
	log.Printf("EXPERIMENTAL ECHO ONLY, no modem or real calls; UDP %s", addr)
	if err = srv.ListenAndServe(ctx, "udp", addr); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}
