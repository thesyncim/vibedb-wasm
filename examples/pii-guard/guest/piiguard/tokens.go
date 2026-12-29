package piiguard

var (
	tokBearer = []byte("bearer")
	tokSecret = []byte("secret")
	tokEmail  = []byte("email")
	tokCard   = []byte("card")
	tokSSN    = []byte("ssn")
	tokLast4  [4]byte
	maskTmp   [32]byte
)

// ScanTokens visits each detected PII span in in (email, card, ssn, bearer, sk)
// in source order with zero heap allocations.
func ScanTokens(in []byte, fn func(kind, masked []byte, offset int64) error) error {
	i := 0
	for i < len(in) {
		b := in[i]
		if b >= 0x80 {
			i++
			continue
		}
		if b == 'B' || b == 'b' {
			if end, ok := matchBearer(in, i); ok {
				if err := fn(tokBearer, redactedBearer, int64(i)); err != nil {
					return err
				}
				i = end
				continue
			}
		}
		if b == 's' {
			if end, ok := matchSK(in, i); ok {
				if err := fn(tokSecret, redactedSK, int64(i)); err != nil {
					return err
				}
				i = end
				continue
			}
		}
		if isLocalChar(b) && b != '.' {
			if at, end, ok := matchEmail(in, i); ok {
				if err := fn(tokEmail, in[at+1:end], int64(i)); err != nil {
					return err
				}
				i = end
				continue
			}
		}
		if isDigit(b) {
			if end, _, ok := matchCard(in, i); ok {
				n := 0
				for k := end - 1; k >= i && n < 4; k-- {
					if isDigit(in[k]) {
						tokLast4[3-n] = in[k]
						n++
					}
				}
				if err := fn(tokCard, tokLast4[4-n:], int64(i)); err != nil {
					return err
				}
				i = end
				continue
			}
			if end, ok := matchSSN(in, i); ok {
				if err := fn(tokSSN, in[i+7:end], int64(i)); err != nil {
					return err
				}
				i = end
				continue
			}
		}
		i++
	}
	return nil
}

// RedactLast4 streams in to write with only card/SSN digits masked to their last 4.
func RedactLast4(in []byte, write func([]byte) error) error {
	i := 0
	plainStart := 0
	flush := func(end int) error {
		if end > plainStart {
			if err := write(in[plainStart:end]); err != nil {
				return err
			}
		}
		return nil
	}
	for i < len(in) {
		b := in[i]
		if isDigit(b) {
			if end, count, ok := matchCard(in, i); ok {
				if err := flush(i); err != nil {
					return err
				}
				toMask := count - 4
				masked := 0
				tp := 0
				for k := i; k < end; k++ {
					ch := in[k]
					if isDigit(ch) {
						if masked < toMask {
							ch = '*'
						}
						masked++
					}
					if tp == len(maskTmp) {
						if err := write(maskTmp[:tp]); err != nil {
							return err
						}
						tp = 0
					}
					maskTmp[tp] = ch
					tp++
				}
				if tp > 0 {
					if err := write(maskTmp[:tp]); err != nil {
						return err
					}
				}
				i = end
				plainStart = end
				continue
			}
			if end, ok := matchSSN(in, i); ok {
				if err := flush(i); err != nil {
					return err
				}
				if err := write(redactedSSN); err != nil {
					return err
				}
				if err := write(in[i+7 : end]); err != nil {
					return err
				}
				i = end
				plainStart = end
				continue
			}
		}
		i++
	}
	return flush(len(in))
}
