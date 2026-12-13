// usb4g-https is an opt-in LAN TLS frontend for the loopback gateway.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"example.com/usb4g/diago-gateway/internal/lanweb"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"time"
)

func run() error {
	listen := flag.String("listen", "", "private IPv4:port")
	cidr := flag.String("clients", "", "permitted client IPv4 CIDR")
	backend := flag.String("backend", "127.0.0.1:18898", "loopback backend")
	certPath := flag.String("cert", "", "PEM certificate")
	keyPath := flag.String("key", "", "private PEM key")
	flag.Parse()
	p, err := netip.ParsePrefix(*cidr)
	if err != nil {
		return err
	}
	handler, err := lanweb.New(*listen, p, *backend)
	if err != nil {
		return err
	}
	keyInfo, err := os.Lstat(*keyPath)
	if err != nil || !keyInfo.Mode().IsRegular() || keyInfo.Mode().Perm()&0077 != 0 {
		return errors.New("TLS key must be a private regular file")
	}
	cert, err := tls.LoadX509KeyPair(*certPath, *keyPath)
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return err
	}
	host, _, _ := net.SplitHostPort(*listen)
	if err = leaf.VerifyHostname(host); err != nil {
		return errors.New("certificate does not match listener")
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		return errors.New("certificate is not currently valid")
	}
	s := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}}
	return s.ListenAndServeTLS("", "")
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "usb4g-https:", err)
		os.Exit(1)
	}
}
