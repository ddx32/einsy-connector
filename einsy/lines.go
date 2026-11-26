package einsy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
)

// maxLine bounds one printer line. The firmware's longest, an M20 LT entry,
// is far below it; a line without a newline past this is noise.
const (
	maxLine   = 4096
	firstLine = 256
	highHalf  = 0x80 // where code page 437 leaves ASCII
)

// readLines turns what the printer sends into lines on out until r fails or
// ctx ends, decoded as PrusaLink's decode_line does: code page 437, surrounding
// white space trimmed and NUL bytes removed. It closes out when it returns.
func readLines(ctx context.Context, r io.Reader, out chan<- string) error {
	defer close(out)

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, firstLine), maxLine)

	for sc.Scan() {
		line := strings.ReplaceAll(strings.TrimSpace(decode437(sc.Bytes())), "\x00", "")

		select {
		case out <- line:
		case <-ctx.Done():
			return fmt.Errorf("einsy: reading the printer: %w", ctx.Err())
		}
	}

	if err := sc.Err(); err != nil {
		return fmt.Errorf("einsy: reading the printer: %w", err)
	}

	return io.EOF
}

// decode437 reads b as code page 437, which is what the printer's LCD font
// and its messages use.
func decode437(b []byte) string {
	ascii := true

	for _, c := range b {
		if c >= highHalf {
			ascii = false

			break
		}
	}

	if ascii {
		return string(b)
	}

	var sb strings.Builder

	for _, c := range b {
		if c < highHalf {
			sb.WriteByte(c)
		} else {
			sb.WriteRune(cp437[c-highHalf])
		}
	}

	return sb.String()
}

var cp437 = [128]rune([]rune(
	"ÇüéâäàåçêëèïîìÄÅÉæÆôöòûùÿÖÜ¢£¥₧ƒáíóúñÑªº¿⌐¬½¼¡«»" +
		"░▒▓│┤╡╢╖╕╣║╗╝╜╛┐└┴┬├─┼╞╟╚╔╩╦╠═╬╧╨╤╥╙╘╒╓╫╪┘┌█▄▌▐▀" +
		"αßΓπΣσµτΦΘΩδ∞φε∩≡±≥≤⌠⌡÷≈°∙·√ⁿ²■ "))
