package proxy

// uniqueValidatedJSON runs after json.Unmarshal has validated the syntax. The
// bounded fast path handles common ASCII keys and short integers; anything that
// needs JSON string decoding or float64 range checks uses the original decoder.
func uniqueValidatedJSON(data []byte) bool {
	p := validatedUniqueParser{data: data}
	result := p.value(0)
	if result == uniqueFallback {
		return uniqueJSON(data)
	}
	return result == uniqueYes
}

type uniqueResult uint8

const (
	uniqueYes uniqueResult = iota
	uniqueNo
	uniqueFallback
)

type keySpan struct{ start, end int }
type validatedUniqueParser struct {
	data []byte
	pos  int
}

func (p *validatedUniqueParser) space() {
	for p.pos < len(p.data) {
		switch p.data[p.pos] {
		case ' ', '\n', '\r', '\t':
			p.pos++
		default:
			return
		}
	}
}
func (p *validatedUniqueParser) str(key bool) (keySpan, uniqueResult) {
	p.pos++
	start := p.pos
	for p.pos < len(p.data) {
		c := p.data[p.pos]
		if c == '"' {
			end := p.pos
			p.pos++
			return keySpan{start, end}, uniqueYes
		}
		if c == '\\' {
			if key {
				return keySpan{}, uniqueFallback
			}
			p.pos += 2
			continue
		}
		if key && c >= 0x80 {
			return keySpan{}, uniqueFallback
		}
		p.pos++
	}
	return keySpan{}, uniqueFallback
}
func asciiEqualFold(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i, c := range a {
		d := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if d >= 'A' && d <= 'Z' {
			d += 'a' - 'A'
		}
		if c != d {
			return false
		}
	}
	return true
}
func (p *validatedUniqueParser) value(depth int) uniqueResult {
	if depth > 32 {
		return uniqueFallback
	}
	p.space()
	switch p.data[p.pos] {
	case '{':
		p.pos++
		p.space()
		if p.data[p.pos] == '}' {
			p.pos++
			return uniqueYes
		}
		var keys [32]keySpan
		n := 0
		for {
			if n == len(keys) {
				return uniqueFallback
			}
			k, r := p.str(true)
			if r != uniqueYes {
				return r
			}
			for _, prev := range keys[:n] {
				if asciiEqualFold(p.data[k.start:k.end], p.data[prev.start:prev.end]) {
					return uniqueNo
				}
			}
			keys[n] = k
			n++
			p.space()
			p.pos++ // colon
			if r := p.value(depth + 1); r != uniqueYes {
				return r
			}
			p.space()
			c := p.data[p.pos]
			p.pos++
			if c == '}' {
				return uniqueYes
			}
			p.space()
		}
	case '[':
		p.pos++
		p.space()
		if p.data[p.pos] == ']' {
			p.pos++
			return uniqueYes
		}
		for {
			if r := p.value(depth + 1); r != uniqueYes {
				return r
			}
			p.space()
			c := p.data[p.pos]
			p.pos++
			if c == ']' {
				return uniqueYes
			}
		}
	case '"':
		_, r := p.str(false)
		return r
	case 't':
		p.pos += 4
		return uniqueYes
	case 'f':
		p.pos += 5
		return uniqueYes
	case 'n':
		p.pos += 4
		return uniqueYes
	default:
		start := p.pos
		for p.pos < len(p.data) {
			c := p.data[p.pos]
			if (c >= '0' && c <= '9') || c == '-' {
				p.pos++
				continue
			}
			if c == '.' || c == 'e' || c == 'E' || c == '+' {
				return uniqueFallback
			}
			break
		}
		if p.pos-start > 15 {
			return uniqueFallback
		}
		return uniqueYes
	}
}
