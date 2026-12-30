// SPDX-License-Identifier: Apache-2.0

package mailservertest

import (
	"encoding/base64"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

func plainAnswer() string {
	return base64.StdEncoding.EncodeToString([]byte("\x00" + User + "\x00" + Password))
}

// ---- SMTP

// Mail is what an SMTP server took.
type Mail struct {
	From string
	To   []string
	Data string
}

// SMTP is a server for sending.
type SMTP struct {
	Log
	Options
	// Auth is what it offers instead of PLAIN.
	Auth string
	// Replies are other answers to a command, by its whole line or its first word. An
	// empty one hangs up. "." is the end of the message, and "body" its first line.
	Replies map[string]string

	taken []Mail
}

// Taken returns what it took.
func (s *SMTP) Taken() []Mail {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Mail(nil), s.taken...)
}

// SMTP starts a server at Host.
func (n *Net) SMTP(port string, s *SMTP) *SMTP {
	n.serve(port, s.Options, &s.Log, s.handle)
	return s
}

func (s *SMTP) handle(p *peer) {
	p.say("220 " + Host + " ESMTP")
	var m Mail
	for {
		line, ok := p.line()
		if !ok {
			return
		}
		verb, _, _ := strings.Cut(line, " ")
		reply, other := s.Replies[line]
		if !other {
			reply, other = s.Replies[verb]
		}
		if other && reply == "" {
			return
		} else if other {
			p.say(reply)
			continue
		}
		switch verb {
		case "EHLO":
			offers := []string{"250-" + Host}
			if !p.secure && !s.NoStartTLS {
				offers = append(offers, "250-STARTTLS")
			}
			auth := s.Auth
			if auth == "" {
				auth = "PLAIN"
			}
			p.say(append(offers, "250-8BITMIME", "250 AUTH "+auth)...)
		case "STARTTLS":
			if !p.start("220 go") {
				return
			}
		case "AUTH":
			good := line == "AUTH PLAIN "+plainAnswer()
			if line == "AUTH LOGIN" {
				p.say("334 VXNlcm5hbWU6")
				user, _ := p.line()
				p.say("334 UGFzc3dvcmQ6")
				pass, _ := p.line()
				good = user == base64.StdEncoding.EncodeToString([]byte(User)) && pass == base64.StdEncoding.EncodeToString([]byte(Password))
			}
			if !good {
				p.say("535 no")
				continue
			}
			p.say("235 yes")
		case "MAIL":
			m = Mail{From: line}
			p.say("250 ok")
		case "RCPT":
			m.To = append(m.To, strings.TrimSuffix(strings.TrimPrefix(line, "RCPT TO:<"), ">"))
			p.say("250 ok")
		case "RSET":
			m = Mail{}
			p.say("250 ok")
		case "DATA":
			p.say("354 go")
			var data strings.Builder
			for {
				line, err := p.r.ReadString('\n')
				if err != nil {
					return
				}
				if _, cut := s.Replies["body"]; cut {
					return
				}
				if line == ".\r\n" {
					break
				}
				data.WriteString(strings.TrimPrefix(line, "."))
			}
			m.Data = data.String()
			reply, other := s.Replies["."]
			if !other || reply == "" { // it has the message, even if nobody learns of it
				s.mu.Lock()
				s.taken = append(s.taken, m)
				s.mu.Unlock()
			}
			if other && reply == "" {
				return
			} else if !other {
				reply = "250 ok"
			}
			p.say(reply)
		case "QUIT":
			p.say("221 bye")
			return
		default:
			p.say("500 what?")
		}
	}
}

// ---- IMAP

// IMAP is a server with one folder.
type IMAP struct {
	Log
	Options
	// Plain offers AUTH=PLAIN too.
	Plain bool
	// Sizes are wrong sizes that it claims, by UID.
	Sizes map[int]int

	state    sync.Mutex
	validity int
	next     int
	messages map[int]string
}

// IMAP starts a server at Host.
func (n *Net) IMAP(port string, s *IMAP) *IMAP {
	s.Reset(1)
	n.serve(port, s.Options, &s.Log, s.handle)
	return s
}

// Reset empties the folder and gives it another UIDVALIDITY.
func (s *IMAP) Reset(validity int) {
	s.state.Lock()
	defer s.state.Unlock()
	s.validity, s.next, s.messages = validity, 1, map[int]string{}
}

// Add puts messages into the folder.
func (s *IMAP) Add(raw ...string) {
	s.state.Lock()
	defer s.state.Unlock()
	for _, m := range raw {
		s.messages[s.next] = m
		s.next++
	}
}

var fetch = regexp.MustCompile(`^UID FETCH (\d+)(?::(\d+))? \((.*)\)$`)

func (s *IMAP) handle(p *peer) {
	p.say("* OK ready, isn't it \"nice")
	for {
		line, ok := p.line()
		if !ok {
			return
		}
		tag, command, _ := strings.Cut(line, " ")
		verb, _, _ := strings.Cut(command, " ")
		switch verb {
		case "CAPABILITY":
			caps := "* CAPABILITY IMAP4rev1"
			if !p.secure {
				if !s.NoStartTLS {
					caps += " STARTTLS"
				}
				caps += " LOGINDISABLED"
			} else if s.Plain {
				caps += " AUTH=PLAIN"
			}
			p.say(caps)
		case "STARTTLS":
			if !p.start(tag + " OK go") {
				return
			}
			continue
		case "AUTHENTICATE":
			p.say("+ ")
			if answer, _ := p.line(); answer != plainAnswer() {
				p.say(tag + " NO")
				continue
			}
		case "LOGIN":
			quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace
			if command != `LOGIN "`+User+`" "`+quote(Password)+`"` {
				p.say(tag + " NO")
				continue
			}
		case "EXAMINE":
			s.state.Lock()
			p.say(`* FLAGS (\Answered \Seen)`, fmt.Sprintf("* %d EXISTS", len(s.messages)), `* OK [PERMANENTFLAGS ()] Read-only`,
				fmt.Sprintf("* OK [UIDVALIDITY %d] valid", s.validity), fmt.Sprintf("* OK [UIDNEXT %d] next", s.next))
			s.state.Unlock()
		case "UID":
			s.fetch(p, command)
		case "LOGOUT":
			p.say("* BYE", tag+" OK")
			return
		default:
			p.say(tag + " BAD")
			continue
		}
		p.say(tag + " OK done")
	}
}

func (s *IMAP) fetch(p *peer, command string) {
	want := fetch.FindStringSubmatch(command)
	if want == nil {
		return
	}
	first, _ := strconv.Atoi(want[1])
	last, err := strconv.Atoi(want[2])
	if err != nil {
		last = first
	}
	s.state.Lock()
	defer s.state.Unlock()
	p.say(`* 1 FETCH (FLAGS (\Seen))`) // news that nobody asked for
	for uid := first; uid <= last; uid++ {
		raw, ok := s.messages[uid]
		if !ok {
			continue
		}
		size := len(raw)
		if other, ok := s.Sizes[uid]; ok {
			size = other
		}
		head, _, _ := strings.Cut(raw, "\r\n\r\n")
		switch {
		case strings.Contains(want[3], "RFC822.SIZE"):
			p.say(fmt.Sprintf(`* %d FETCH (FLAGS (\Recent) UID %d RFC822.SIZE %d)`, uid, uid, size))
		case strings.Contains(want[3], "BODY.PEEK[HEADER]"):
			head += "\r\n\r\n"
			p.say(fmt.Sprintf("* %d FETCH (UID %d BODY[HEADER]<0> {%d}\r\n%s)", uid, uid, len(head), head))
		case strings.Contains(want[3], "BODY.PEEK[]"):
			p.say(fmt.Sprintf("* %d FETCH (BODY[]<0> {%d}\r\n%s UID %d)", uid, len(raw), raw, uid))
		}
	}
}

// ---- POP3

// Stored is a message of a POP3 server.
type Stored struct{ UIDL, Raw string }

// POP3 is a server with one account.
type POP3 struct {
	Log
	Options
	NoUIDL bool
	// Sizes are wrong sizes that it claims, by UIDL.
	Sizes map[string]int

	state    sync.Mutex
	messages []Stored
}

// POP3 starts a server at Host.
func (n *Net) POP3(port string, s *POP3) *POP3 {
	n.serve(port, s.Options, &s.Log, s.handle)
	return s
}

// Set replaces the messages.
func (s *POP3) Set(messages ...Stored) {
	s.state.Lock()
	defer s.state.Unlock()
	s.messages = messages
}

func stuffed(raw string) string {
	raw = strings.TrimSuffix(raw, "\r\n")
	return "+OK\r\n" + strings.TrimPrefix(strings.ReplaceAll("\r\n"+raw, "\r\n.", "\r\n.."), "\r\n") + "\r\n."
}

func (s *POP3) handle(p *peer) {
	p.say("+OK ready")
	s.state.Lock()
	messages := s.messages
	s.state.Unlock()
	for {
		line, ok := p.line()
		if !ok {
			return
		}
		verb, rest, _ := strings.Cut(line, " ")
		number, _, _ := strings.Cut(rest, " ")
		n, _ := strconv.Atoi(number)
		switch {
		case verb == "CAPA" && s.NoStartTLS:
			p.say("+OK", "USER", ".")
		case verb == "CAPA":
			p.say("+OK", "USER", "STLS", ".")
		case verb == "STLS":
			if !p.start("+OK go") {
				return
			}
		case line == "USER "+User, line == "PASS "+Password:
			p.say("+OK")
		case verb == "UIDL" && !s.NoUIDL:
			p.say("+OK")
			for i, m := range messages {
				p.say(fmt.Sprintf("%d %s", i+1, m.UIDL))
			}
			p.say(".")
		case verb == "LIST":
			p.say("+OK")
			for i, m := range messages {
				size, ok := s.Sizes[m.UIDL]
				if !ok {
					size = len(m.Raw)
				}
				p.say(fmt.Sprintf("%d %d", i+1, size))
			}
			p.say(".")
		case verb == "RETR" && n > 0 && n <= len(messages):
			p.say(stuffed(messages[n-1].Raw))
		case verb == "TOP" && n > 0 && n <= len(messages):
			head, _, _ := strings.Cut(messages[n-1].Raw, "\r\n\r\n")
			p.say(stuffed(head + "\r\n\r\n"))
		case verb == "QUIT":
			p.say("+OK bye")
			return
		default:
			p.say("-ERR no")
		}
	}
}
