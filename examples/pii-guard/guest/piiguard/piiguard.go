package piiguard

// Guest ABI error codes matching VibeDB's Columnar Batch ABI.
const (
	ErrInvalidArg     int32 = -1
	ErrOutputTooSmall int32 = -2
	ErrFault          int32 = -3
)

const (
	minCardDigits = 13
	maxCardDigits = 19
	minSKLen      = 4
)

var (
	redactedBearer = []byte("Bearer [REDACTED]")
	redactedSK     = []byte("sk_[REDACTED]")
	redactedSSN    = []byte("***-**-")
	redactedEmail  = []byte("***@")
)

type writer struct {
	dst []byte
	pos int
}

func (w *writer) byte(b byte) bool {
	if w.pos >= len(w.dst) {
		return false
	}
	w.dst[w.pos] = b
	w.pos++
	return true
}

func (w *writer) bytes(p []byte) bool {
	if len(p) > len(w.dst)-w.pos {
		return false
	}
	copy(w.dst[w.pos:], p)
	w.pos += len(p)
	return true
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isAlnum(b byte) bool {
	return isASCIIAlpha(b) || isDigit(b)
}

func lowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func isLocalChar(b byte) bool {
	if isAlnum(b) {
		return true
	}
	switch b {
	case '.', '_', '%', '+', '-':
		return true
	default:
		return false
	}
}

func isDomainChar(b byte) bool {
	return isAlnum(b) || b == '-' || b == '.'
}

func isBearerTokenChar(b byte) bool {
	if isAlnum(b) {
		return true
	}
	switch b {
	case '.', '_', '~', '+', '/', '=', '-':
		return true
	default:
		return false
	}
}

func isSKChar(b byte) bool {
	return isAlnum(b) || b == '_' || b == '-'
}

func isWordBoundaryBefore(in []byte, i int) bool {
	if i == 0 {
		return true
	}
	prev := in[i-1]
	return !isAlnum(prev) && prev != '_'
}

func isCardBoundaryBefore(in []byte, i int) bool {
	if i == 0 {
		return true
	}
	prev := in[i-1]
	return !isAlnum(prev)
}

func isCardBoundaryAfter(in []byte, end int) bool {
	if end >= len(in) {
		return true
	}
	return !isAlnum(in[end])
}

func isSSNBoundaryBefore(in []byte, i int) bool {
	if i == 0 {
		return true
	}
	prev := in[i-1]
	if isAlnum(prev) {
		return false
	}
	if prev == '-' && i >= 2 && isDigit(in[i-2]) {
		return false
	}
	return true
}

func isSSNBoundaryAfter(in []byte, end int) bool {
	if end >= len(in) {
		return true
	}
	next := in[end]
	if isAlnum(next) {
		return false
	}
	if next == '-' && end+1 < len(in) && isDigit(in[end+1]) {
		return false
	}
	return true
}

// matchBearer matches "Bearer <token>" (case-insensitive keyword) at i.
func matchBearer(in []byte, i int) (end int, ok bool) {
	if i+7 >= len(in) || !isWordBoundaryBefore(in, i) {
		return 0, false
	}
	if lowerASCII(in[i]) != 'b' ||
		lowerASCII(in[i+1]) != 'e' ||
		lowerASCII(in[i+2]) != 'a' ||
		lowerASCII(in[i+3]) != 'r' ||
		lowerASCII(in[i+4]) != 'e' ||
		lowerASCII(in[i+5]) != 'r' {
		return 0, false
	}
	j := i + 6
	if in[j] != ' ' && in[j] != '\t' {
		return 0, false
	}
	for j < len(in) && (in[j] == ' ' || in[j] == '\t') {
		j++
	}
	tokStart := j
	for j < len(in) && isBearerTokenChar(in[j]) {
		j++
	}
	if j == tokStart {
		return 0, false
	}
	return j, true
}

// matchSK matches "sk_<secret>" at a word boundary with at least minSKLen secret bytes.
func matchSK(in []byte, i int) (end int, ok bool) {
	if i+3+minSKLen > len(in) || !isWordBoundaryBefore(in, i) {
		return 0, false
	}
	if in[i] != 's' || in[i+1] != 'k' || in[i+2] != '_' {
		return 0, false
	}
	j := i + 3
	for j < len(in) && isSKChar(in[j]) {
		j++
	}
	if j-(i+3) < minSKLen {
		return 0, false
	}
	return j, true
}

// matchEmail matches a valid ASCII email address starting at i.
func matchEmail(in []byte, i int) (atPos, end int, ok bool) {
	if i > 0 && (isLocalChar(in[i-1]) || in[i-1] == '@') {
		return 0, 0, false
	}
	if i >= len(in) || !isLocalChar(in[i]) || in[i] == '.' {
		return 0, 0, false
	}
	j := i
	for j < len(in) && isLocalChar(in[j]) {
		j++
	}
	if j == i || j >= len(in) || in[j] != '@' || in[j-1] == '.' {
		return 0, 0, false
	}
	at := j
	domStart := at + 1
	if domStart >= len(in) || !isAlnum(in[domStart]) {
		return 0, 0, false
	}
	j = domStart
	for j < len(in) && isDomainChar(in[j]) {
		j++
	}
	// Do not consume trailing sentence punctuation dots (e.g. "a@b.com.").
	for j > domStart && in[j-1] == '.' {
		j--
	}
	// Reject if immediately followed by characters that extend the domain label or another '@'.
	if j < len(in) && (isAlnum(in[j]) || in[j] == '-' || in[j] == '_' || in[j] == '@') {
		return 0, 0, false
	}
	// Validate labels: at least one dot, no empty labels, TLD >= 2 ASCII letters.
	lastDot := -1
	labelLen := 0
	for k := domStart; k < j; k++ {
		if in[k] == '.' {
			if labelLen == 0 {
				return 0, 0, false
			}
			lastDot = k
			labelLen = 0
			continue
		}
		if in[k] == '-' && (labelLen == 0 || k+1 == j || in[k+1] == '.') {
			return 0, 0, false
		}
		labelLen++
	}
	if lastDot < 0 || labelLen < 2 {
		return 0, 0, false
	}
	for k := lastDot + 1; k < j; k++ {
		if !isASCIIAlpha(in[k]) {
			return 0, 0, false
		}
	}
	return at, j, true
}

// matchSSN matches a US SSN pattern (DDD-DD-DDDD) at clean boundaries.
func matchSSN(in []byte, i int) (end int, ok bool) {
	if i+11 > len(in) || !isSSNBoundaryBefore(in, i) {
		return 0, false
	}
	if !isDigit(in[i]) || !isDigit(in[i+1]) || !isDigit(in[i+2]) ||
		in[i+3] != '-' ||
		!isDigit(in[i+4]) || !isDigit(in[i+5]) ||
		in[i+6] != '-' ||
		!isDigit(in[i+7]) || !isDigit(in[i+8]) || !isDigit(in[i+9]) || !isDigit(in[i+10]) {
		return 0, false
	}
	if !isSSNBoundaryAfter(in, i+11) {
		return 0, false
	}
	return i + 11, true
}

// matchCard matches a Luhn-valid sequence of 13..19 digits with optional single
// space or dash separators starting at i.
func matchCard(in []byte, i int) (end, digitCount int, ok bool) {
	if i >= len(in) || !isDigit(in[i]) || !isCardBoundaryBefore(in, i) {
		return 0, 0, false
	}
	var digits [maxCardDigits]byte
	j := i
	n := 0
	allZero := true
	lastDigitEnd := i

	for j < len(in) {
		b := in[j]
		if isDigit(b) {
			if n >= maxCardDigits {
				return 0, 0, false
			}
			d := b - '0'
			if d != 0 {
				allZero = false
			}
			digits[n] = d
			n++
			j++
			lastDigitEnd = j
			continue
		}
		if (b == ' ' || b == '-') && j+1 < len(in) && isDigit(in[j+1]) {
			j++
			continue
		}
		break
	}
	if n < minCardDigits || allZero {
		return 0, 0, false
	}
	if !isCardBoundaryAfter(in, lastDigitEnd) {
		return 0, 0, false
	}
	if !luhnDigits(digits[:n]) {
		return 0, 0, false
	}
	return lastDigitEnd, n, true
}

func luhnDigits(digits []byte) bool {
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i])
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}

// RedactPII writes a redacted copy of in into dst and returns the number of
// bytes written, or ErrOutputTooSmall if dst is insufficient.
func RedactPII(in, dst []byte) int {
	w := writer{dst: dst}
	i := 0
	for i < len(in) {
		b := in[i]
		// Fast path: non-ASCII UTF-8 bytes pass through untouched.
		if b >= 0x80 {
			if !w.byte(b) {
				return int(ErrOutputTooSmall)
			}
			i++
			continue
		}
		if b == 'B' || b == 'b' {
			if end, ok := matchBearer(in, i); ok {
				if !w.bytes(redactedBearer) {
					return int(ErrOutputTooSmall)
				}
				i = end
				continue
			}
		}
		if b == 's' {
			if end, ok := matchSK(in, i); ok {
				if !w.bytes(redactedSK) {
					return int(ErrOutputTooSmall)
				}
				i = end
				continue
			}
		}
		if isLocalChar(b) && b != '.' {
			if at, end, ok := matchEmail(in, i); ok {
				if !w.byte(in[i]) || !w.bytes(redactedEmail) || !w.bytes(in[at+1:end]) {
					return int(ErrOutputTooSmall)
				}
				i = end
				continue
			}
		}
		if isDigit(b) {
			if end, count, ok := matchCard(in, i); ok {
				toMask := count - 4
				masked := 0
				for k := i; k < end; k++ {
					ch := in[k]
					if isDigit(ch) {
						if masked < toMask {
							ch = '*'
						}
						masked++
					}
					if !w.byte(ch) {
						return int(ErrOutputTooSmall)
					}
				}
				i = end
				continue
			}
			if end, ok := matchSSN(in, i); ok {
				if !w.bytes(redactedSSN) || !w.bytes(in[i+7:end]) {
					return int(ErrOutputTooSmall)
				}
				i = end
				continue
			}
		}
		if !w.byte(b) {
			return int(ErrOutputTooSmall)
		}
		i++
	}
	return w.pos
}

// ExtractDomain writes the lowercase domain of the first valid email address in
// in into dst and returns the number of bytes written (0 if no email is found),
// or ErrOutputTooSmall if dst is insufficient.
func ExtractDomain(in, dst []byte) int {
	for i := 0; i < len(in); i++ {
		b := in[i]
		if !isLocalChar(b) || b == '.' {
			continue
		}
		if at, end, ok := matchEmail(in, i); ok {
			domLen := end - (at + 1)
			if domLen > len(dst) {
				return int(ErrOutputTooSmall)
			}
			for k := 0; k < domLen; k++ {
				dst[k] = lowerASCII(in[at+1+k])
			}
			return domLen
		}
	}
	return 0
}

// LuhnValid reports whether in contains a Luhn-valid 13..19 digit card number
// (with optional single space or dash separators).
func LuhnValid(in []byte) bool {
	for i := 0; i < len(in); i++ {
		if !isDigit(in[i]) {
			continue
		}
		if _, _, ok := matchCard(in, i); ok {
			return true
		}
	}
	return false
}

// WriteLuhnValid writes ASCII "1" or "0" into dst.
func WriteLuhnValid(in, dst []byte) int {
	if len(dst) < 1 {
		return int(ErrOutputTooSmall)
	}
	if LuhnValid(in) {
		dst[0] = '1'
	} else {
		dst[0] = '0'
	}
	return 1
}
