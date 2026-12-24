package board

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// browserPage is the one page of a headless browser, driven over the DevTools
// pipe. Its size is set through the browser's device metrics before the page
// under test loads. A window size cannot do that: Chrome keeps a window at least
// 500px wide, and shrinking it after the start races the first load.
type browserPage struct {
	t        *testing.T
	ctx      context.Context
	cmd      *exec.Cmd
	commands *os.File
	replies  *os.File
	reader   *bufio.Reader
	log      string // the browser's stderr
	session  string
	id       int
}

// browserDOM loads address in a page of width by height and returns the document
// once the script expression done is true. See dom.
func browserDOM(ctx context.Context, t *testing.T, chrome, address string, width, height int, done string, flags ...string) []byte {
	t.Helper()
	page := openBrowserPage(ctx, t, chrome, address, width, height, flags...)
	defer page.close()
	return page.dom(done)
}

// openBrowserPage starts a browser, sets its page to width by height and then
// loads address. ctx bounds every wait on the page. The caller closes it.
func openBrowserPage(ctx context.Context, t *testing.T, chrome, address string, width, height int, flags ...string) *browserPage {
	t.Helper()
	dir := t.TempDir()
	commandsRead, commands, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	replies, repliesWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(dir, "chrome.log"))
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{"--headless", "--no-first-run", "--disable-gpu", "--remote-debugging-pipe",
		"--user-data-dir=" + filepath.Join(dir, "chrome")}, flags...)
	cmd := exec.Command(chrome, append(args, "about:blank")...)
	cmd.ExtraFiles = []*os.File{commandsRead, repliesWrite} // the browser's descriptors 3 and 4
	cmd.Stderr = log
	err = cmd.Start()
	_, _, _ = commandsRead.Close(), repliesWrite.Close(), log.Close()
	if err != nil {
		t.Fatalf("headless browser: %v", err)
	}
	p := &browserPage{t: t, ctx: ctx, cmd: cmd, commands: commands, replies: replies,
		reader: bufio.NewReader(replies), log: log.Name()}
	opened := false
	defer func() {
		if !opened {
			p.close()
		}
	}()

	var target struct {
		TargetID string `json:"targetId"`
	}
	p.must("Target.createTarget", map[string]any{"url": "about:blank"}, &target)
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	p.must("Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached)
	p.session = attached.SessionID
	p.must("Emulation.setDeviceMetricsOverride",
		map[string]any{"width": width, "height": height, "deviceScaleFactor": 1, "mobile": false}, nil)
	var navigated struct {
		ErrorText string `json:"errorText"`
	}
	p.must("Page.navigate", map[string]any{"url": address}, &navigated)
	if navigated.ErrorText != "" {
		p.fatalf("load %s: %s", address, navigated.ErrorText)
	}
	opened = true
	return p
}

// dom waits for done to be true and returns the document. When ctx ends first it
// returns the document as it is then, so the caller fails showing that state.
func (p *browserPage) dom(done string) []byte {
	p.t.Helper()
	deadline, _ := p.ctx.Deadline()
	for p.ctx.Err() == nil {
		var ready bool
		// An evaluation can fail while the page is between two documents.
		if err := p.evaluate(deadline, "Boolean("+done+")", &ready); err == nil && ready {
			break
		}
		select {
		case <-p.ctx.Done():
		case <-time.After(20 * time.Millisecond):
		}
	}
	var html string
	if err := p.evaluate(time.Now().Add(5*time.Second), "document.documentElement.outerHTML", &html); err != nil {
		p.fatalf("read the page: %v", err)
	}
	return []byte(html)
}

func (p *browserPage) evaluate(deadline time.Time, expression string, value any) error {
	var reply struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if err := p.call(deadline, "Runtime.evaluate", map[string]any{"expression": expression, "returnByValue": true}, &reply); err != nil {
		return err
	}
	if reply.ExceptionDetails != nil {
		return fmt.Errorf("evaluate %s: %s", expression, reply.ExceptionDetails)
	}
	return json.Unmarshal(reply.Result.Value, value)
}

// call sends one DevTools command and reads up to its reply, past any events.
func (p *browserPage) call(deadline time.Time, method string, params, result any) error {
	p.id++
	command := map[string]any{"id": p.id, "method": method, "params": params}
	if p.session != "" {
		command["sessionId"] = p.session
	}
	message, err := json.Marshal(command)
	if err != nil {
		return err
	}
	if err := errors.Join(p.commands.SetWriteDeadline(time.Time{}), p.replies.SetReadDeadline(deadline)); err != nil {
		return err
	}
	if _, err := p.commands.Write(append(message, 0)); err != nil {
		return err
	}
	for {
		line, err := p.reader.ReadBytes(0)
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		var reply struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(line[:len(line)-1], &reply); err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		if reply.ID != p.id {
			continue
		}
		if reply.Error != nil {
			return fmt.Errorf("%s: %s", method, reply.Error)
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(reply.Result, result)
	}
}

func (p *browserPage) must(method string, params, result any) {
	p.t.Helper()
	deadline, _ := p.ctx.Deadline()
	if err := p.call(deadline, method, params, result); err != nil {
		p.fatalf("%v", err)
	}
}

func (p *browserPage) fatalf(format string, args ...any) {
	p.t.Helper()
	if log, err := os.ReadFile(p.log); err == nil {
		p.t.Logf("browser stderr: %s", log)
	}
	p.t.Fatalf("headless browser: "+format, args...)
}

// close asks the browser to quit, so it closes its helpers before the profile is
// removed, and kills it if it does not.
func (p *browserPage) close() {
	p.session = ""
	_ = p.call(time.Now().Add(5*time.Second), "Browser.close", nil, nil)
	killed := time.AfterFunc(5*time.Second, func() { _ = p.cmd.Process.Kill() })
	_ = p.cmd.Wait()
	killed.Stop()
	_, _ = p.commands.Close(), p.replies.Close()
}
