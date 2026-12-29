package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"plainote/core"
)

// configureAndroidNetAndTLS ensures HTTPS WebDAV works cleanly in a CGO_ENABLED=0
// Linux binary running on Android (where /etc/resolv.conf and /etc/ssl/certs do not exist).
func configureAndroidNetAndTLS(dnsCSV string) {
	// 1. Point Go's x509 root CA loader to Android's system CA certificate store
	if os.Getenv("SSL_CERT_DIR") == "" {
		for _, dir := range []string{"/apex/com.android.conscrypt/cacerts", "/system/etc/security/cacerts"} {
			if st, err := os.Stat(dir); err == nil && st.IsDir() {
				_ = os.Setenv("SSL_CERT_DIR", dir)
				break
			}
		}
	}

	// 2. Configure pure-Go DNS resolver using Android system DNS + reliable public fallbacks
	var servers []string
	for _, s := range strings.Split(dnsCSV, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.Contains(s, ":") {
			s = net.JoinHostPort(s, "53")
		}
		servers = append(servers, s)
	}
	servers = append(servers, "223.5.5.5:53", "119.29.29.29:53", "8.8.8.8:53")

	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := &net.Dialer{Timeout: 4 * time.Second}
			var lastErr error
			for _, srv := range servers {
				conn, err := d.DialContext(ctx, "udp", srv)
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
	}
}

func main() {
	dataDir := flag.String("data-dir", "", "App private data directory for vaults.json and secrets.json")
	defaultVault := flag.String("default-vault", "", "Default vault directory on shared storage")
	portFile := flag.String("port-file", "", "File path where actual http://127.0.0.1:<port> is written")
	dnsServers := flag.String("dns", "", "Comma-separated DNS server IPs from Android ConnectivityManager")
	flag.Parse()

	configureAndroidNetAndTLS(*dnsServers)

	if *dataDir == "" {
		fmt.Fprintln(os.Stderr, "missing -data-dir")
		os.Exit(1)
	}
	if *defaultVault == "" {
		*defaultVault = filepath.Join(*dataDir, "我的想法")
	}

	mgr, err := core.NewVaultManager(*dataDir, *defaultVault, "and")
	if err != nil {
		fmt.Fprintln(os.Stderr, "init vault manager error:", err)
		os.Exit(1)
	}

	srv := core.NewServer(mgr, core.ServerOptions{
		Platform:   "android",
		DefaultDir: filepath.Dir(*defaultVault),
	})
	defer srv.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen error:", err)
		os.Exit(1)
	}
	url := "http://" + ln.Addr().String()
	if *portFile != "" {
		tmp := *portFile + ".tmp"
		_ = os.WriteFile(tmp, []byte(url), 0644)
		_ = os.Rename(tmp, *portFile)
	}
	fmt.Println("PLAINOTE_READY=" + url)
	_ = http.Serve(ln, srv.Handler())
}
