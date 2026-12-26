package sqldata

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Words, quoted names, strings, parameters, numbers and single signs.
var tokens = map[Dialect]*regexp.Regexp{
	Postgres: regexp.MustCompile(`'(?:[^']|'')*'|"[^"]*"|\$\d+|[\pL_][\pL\pN_$]*|\d+(?:\.\d+)?|::|\S`),
	MySQL:    regexp.MustCompile("'(?:[^'\\\\]|''|\\\\[\\s\\S])*'|\"(?:[^\"\\\\]|\"\"|\\\\[\\s\\S])*\"|`[^`]*`|@@[\\w.]+|[\\pL_][\\pL\\pN_$]*|\\d+(?:\\.\\d+)?|\\S"),
}

type parser struct {
	tokens  []string
	dialect Dialect
}

// fill puts the parameters into the query. They become strings or numbers, never SQL.
func (p *parser) fill(parameters []*string) {
	position := 0
	for i, t := range p.tokens {
		n := 0
		if p.dialect == Postgres && len(t) > 1 && t[0] == '$' {
			n, _ = strconv.Atoi(t[1:])
		} else if p.dialect == MySQL && t == "?" {
			position++
			n = position
		}
		if n < 1 || n > len(parameters) || parameters[n-1] == nil {
			continue
		}
		value := *parameters[n-1]
		if _, err := strconv.Atoi(value); err != nil || value[0] < '0' {
			value = "'" + strings.ReplaceAll(value, "'", "''") + "'"
		}
		p.tokens[i] = value
	}
}

func (p *parser) done() bool { return len(p.tokens) == 0 }

func (p *parser) peek() string {
	if p.done() {
		return ""
	}
	return p.tokens[0]
}

func (p *parser) next() string {
	t := p.peek()
	if t != "" {
		p.tokens = p.tokens[1:]
	}
	return t
}

func (p *parser) accept(word string) bool {
	if !strings.EqualFold(p.peek(), word) || p.done() {
		return false
	}
	p.next()
	return true
}

// name reads a name such as users, public.users or "Users".
func (p *parser) name() (string, bool) {
	var parts []string
	for {
		t := p.peek()
		switch {
		case t != "" && (t[0] == '_' || t[0] >= 0x80 || t[0]|0x20 >= 'a' && t[0]|0x20 <= 'z'):
			if p.dialect == Postgres {
				t = strings.ToLower(t)
			}
		case len(t) > 1 && (t[0] == '`' || t[0] == '"' && p.dialect == Postgres):
			t = t[1 : len(t)-1]
		default:
			return strings.Join(parts, "."), false
		}
		p.next()
		parts = append(parts, t)
		if !p.accept(".") {
			return strings.Join(parts, "."), true
		}
	}
}

// until returns the tokens before one of the words outside of parentheses.
func (p *parser) until(words ...string) []string {
	n, depth := 0, 0
	for ; n < len(p.tokens) && (depth > 0 || !slices.Contains(words, strings.ToLower(p.tokens[n]))); n++ {
		switch p.tokens[n] {
		case "(":
			depth++
		case ")":
			depth--
		}
	}
	head := p.tokens[:n]
	p.tokens = p.tokens[n:]
	return head
}

// literal reads a string or number.
func literal(t string) (string, bool) {
	if len(t) > 1 && (t[0] == '\'' || t[0] == '"') && t[len(t)-1] == t[0] {
		return strings.ReplaceAll(t[1:len(t)-1], t[:1]+t[:1], t[:1]), true
	}
	return t, t != "" && t[0] >= '0' && t[0] <= '9'
}

// value reads a constant. A parameter that the handler could not read counts as NULL.
func (p *parser) value() (value string, null, ok bool) {
	sign := ""
	if p.accept("-") {
		sign = "-"
	}
	t := p.next()
	switch word := strings.ToLower(t); {
	case t == "":
		return "", false, false
	case t[0] == '"' && p.dialect == Postgres: // a name
		return "", false, false
	case word == "null" || word == "default" || t[0] == '$' || t == "?":
		null, ok = true, true
	case word == "true" || word == "false":
		value, ok = word[:1], true
	case word == "now" || word == "current_timestamp":
		value, ok = time.Now().UTC().Format(TimeLayout), true
		if p.accept("(") {
			if !p.accept(")") {
				p.next()
				ok = p.accept(")")
			}
		} else if word == "now" {
			ok = false
		}
	default:
		value, ok = literal(t)
	}
	for p.accept("::") {
		if _, named := p.name(); !named {
			return "", false, false
		}
		for _, word := range []string{"without", "with", "time", "zone", "varying"} {
			p.accept(word)
		}
	}
	return sign + value, null, ok
}
