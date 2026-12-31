// Command env adds what "make start" needs and .env doesn't have yet: a token, and a free
// port for the server. Both stay the same from then on, so that a login keeps working.
// Compose reads .env by itself.
package main

import (
	"bytes"
	crand "crypto/rand"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func main() {
	root := os.Getenv("BUILD_WORKSPACE_DIRECTORY")
	if root == "" {
		fmt.Fprintln(os.Stderr, "usage: ./tools/bazel run //tools/env")
		os.Exit(2)
	}
	if err := complete(filepath.Join(root, ".env")); err != nil {
		fmt.Fprintf(os.Stderr, "env: %v\n", err)
		os.Exit(1)
	}
}

// complete adds the settings that the file lacks, and changes nothing else in it. A new
// file is readable by its owner only, because the token gives access to everything.
func complete(path string) (err error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closed := file.Close(); err == nil {
			err = closed
		}
	}()
	var old bytes.Buffer
	if _, err := old.ReadFrom(file); err != nil {
		return err
	}

	var added strings.Builder
	if !has(old.String(), "SCM_ADMIN_TOKEN") {
		token := make([]byte, 32)
		crand.Read(token) // never fails
		fmt.Fprintf(&added, "SCM_ADMIN_TOKEN=%s\n", hex.EncodeToString(token))
	}
	if !has(old.String(), "SCM_PORT") {
		fmt.Fprintf(&added, "SCM_PORT=%d\n", freePort())
	}
	if added.Len() == 0 {
		return nil
	}
	// So that a last line without an end doesn't run into the next one.
	if old.Len() > 0 && !bytes.HasSuffix(old.Bytes(), []byte("\n")) {
		_, err = file.WriteString("\n" + added.String())
	} else {
		_, err = file.WriteString(added.String())
	}
	return err
}

func has(content, name string) bool {
	for line := range strings.Lines(content) {
		if strings.HasPrefix(line, name+"=") {
			return true
		}
	}
	return false
}

// freePort returns a port that nothing on this machine answers on.
func freePort() int {
	for {
		// Systems hand out ports from 32768 up to whoever asks for any, so one from there
		// could be taken by the next start.
		port := 20000 + rand.IntN(10000)
		conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			return port
		}
		conn.Close()
	}
}
