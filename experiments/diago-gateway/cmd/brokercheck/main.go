// brokercheck is a read-only diagnostic client. It refuses to send dial,
// answer, hangup, arbitrary AT, SMS commands, or audio management commands.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"time"
)

func main() {
	path := flag.String("socket", "", "Unix socket path (required)")
	flag.Parse()
	if *path == "" {
		fmt.Fprintln(os.Stderr, "socket required")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var d net.Dialer
	c, e := d.DialContext(ctx, "unix", *path)
	if e != nil {
		fmt.Fprintln(os.Stderr, "broker unavailable")
		os.Exit(1)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if e = json.NewEncoder(c).Encode(map[string]any{"id": 1, "method": "modem.status"}); e != nil {
		fmt.Fprintln(os.Stderr, "request failed")
		os.Exit(1)
	}
	line, prefix, e := bufio.NewReaderSize(c, 4096).ReadLine()
	if e != nil || prefix || len(line) > 4096 {
		fmt.Fprintln(os.Stderr, "invalid response")
		os.Exit(1)
	}
	var msg struct {
		ID     int `json:"id"`
		Result *struct {
			Connected bool `json:"connected"`
			Ambiguous bool `json:"ambiguous"`
		} `json:"result"`
		Error string `json:"error"`
	}
	if json.Unmarshal(line, &msg) != nil || msg.ID != 1 || msg.Error != "" || msg.Result == nil {
		fmt.Fprintln(os.Stderr, "status unavailable")
		os.Exit(1)
	}
	fmt.Printf("connected=%t ambiguous=%t\n", msg.Result.Connected, msg.Result.Ambiguous)
}
