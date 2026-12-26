package postgres

import (
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers/sqldata"
)

var columnTypes = map[sqldata.Type]struct{ oid, size int }{
	sqldata.Text: {25, -1}, sqldata.Int: {23, 4}, sqldata.Numeric: {1700, -1}, sqldata.Timestamp: {1114, 8}, sqldata.Bool: {16, 1},
}

var epoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

var typeNames = map[sqldata.Type]string{
	sqldata.Int: "integer", sqldata.Numeric: "numeric", sqldata.Timestamp: "timestamp", sqldata.Bool: "boolean",
}

// inBinary writes a value in the binary format, which some drivers ask for. Profiles only
// hold values that fit their type.
func inBinary(t sqldata.Type, value string) []byte {
	switch t {
	case sqldata.Int:
		n, _ := strconv.Atoi(value)
		return int32bytes(n)
	case sqldata.Bool:
		if value == "t" {
			return []byte{1}
		}
		return []byte{0}
	case sqldata.Timestamp:
		at, _ := time.Parse(sqldata.TimeLayout, value)
		since := at.Sub(epoch)
		return binary.BigEndian.AppendUint64(nil, uint64(since.Microseconds()))
	case sqldata.Numeric:
		return numeric(value)
	}
	return []byte(value)
}

// numeric writes a decimal number as groups of four digits.
func numeric(value string) []byte {
	sign := 0
	if rest, ok := strings.CutPrefix(value, "-"); ok {
		sign, value = 0x4000, rest
	}
	whole, fraction, _ := strings.Cut(value, ".")
	scale := len(fraction)
	whole = strings.Repeat("0", (4-len(whole)%4)%4) + whole
	fraction += strings.Repeat("0", (4-len(fraction)%4)%4)
	digits := whole + fraction
	data := int16bytes(len(digits) / 4)
	data = append(data, int16bytes(len(whole)/4-1)...) // weight of the first group
	data = append(data, int16bytes(sign)...)
	data = append(data, int16bytes(scale)...)
	for i := 0; i < len(digits); i += 4 {
		n, _ := strconv.Atoi(digits[i : i+4])
		data = append(data, int16bytes(n)...)
	}
	return data
}

// fromBinary returns the text of a parameter in the binary format. The type is an OID.
func fromBinary(kind int, value string) (string, bool) {
	switch kind {
	case 20, 21, 23: // whole numbers of 8, 2 and 4 bytes
		return strconv.FormatInt(signed(value), 10), true
	case 25, 1043: // text looks the same in both formats
		return value, true
	case 16: // boolean
		return strconv.FormatBool(integer(value) != 0), true
	case 700:
		return strconv.FormatFloat(float64(math.Float32frombits(uint32(integer(value)))), 'f', -1, 32), true
	case 701:
		return strconv.FormatFloat(math.Float64frombits(uint64(integer(value))), 'f', -1, 64), true
	case 1082: // date, in days since 2000
		return epoch.AddDate(0, 0, int(int32(signed(value)))).Format(time.DateOnly), true
	case 1114, 1184: // timestamp without and with time zone, in microseconds since 2000
		return time.UnixMicro(epoch.UnixMicro() + signed(value)).UTC().Format(sqldata.TimeLayout), true
	case 1700:
		return fromNumeric(value)
	}
	return "", false
}

// fromNumeric is the reverse of numeric.
func fromNumeric(value string) (string, bool) {
	if len(value) < 8 {
		return "", false
	}
	weight, sign, scale := int(signed(value[2:4])), integer(value[4:6]), integer(value[6:8])
	groups := value[8:]
	if weight > 100 || weight < -100 || scale > 400 || sign != 0 && sign != 0x4000 || len(groups)%2 != 0 {
		return "", false // also NaN and infinity
	}
	group := func(i int) string {
		if i < 0 || 2*i >= len(groups) {
			return "0000"
		}
		return fmt.Sprintf("%04d", integer(groups[2*i:2*i+2]))
	}
	whole, fraction := "", ""
	for i := 0; i <= weight; i++ {
		whole += group(i)
	}
	for i := weight + 1; len(fraction) < scale; i++ {
		fraction += group(i)
	}
	text := strings.TrimLeft(whole, "0")
	if text == "" {
		text = "0"
	}
	if scale > 0 {
		text += "." + fraction[:scale]
	}
	if sign != 0 {
		text = "-" + text
	}
	return text, true
}

// readBind reads the end of a Bind message: formats of the parameters, the parameters, and
// the formats of the result. A parameter that is NULL or of an unknown type is nil.
func readBind(body, types string) (parameters []*string, formats []bool) {
	ok := true
	next := func(size int) string {
		if size < 0 || len(body) < size {
			ok, size = false, 0
		}
		head := body[:size]
		body = body[size:]
		return head
	}
	list := func() []bool {
		var out []bool
		for count := integer(next(2)); ok && count > 0; count-- {
			out = append(out, integer(next(2)) == 1)
		}
		return out
	}
	binaries := list()
	count := integer(next(2))
	for i := 0; ok && i < count; i++ {
		length := next(4)
		if length == "\xff\xff\xff\xff" { // NULL
			parameters = append(parameters, nil)
			continue
		}
		value := next(integer(length))
		format := i
		if len(binaries) == 1 {
			format = 0
		}
		if format < len(binaries) && binaries[format] {
			kind, known := 0, false
			if len(types) >= 4*(i+1) {
				kind = integer(types[4*i : 4*i+4])
			}
			if value, known = fromBinary(kind, value); !known {
				parameters = append(parameters, nil)
				continue
			}
		}
		parameters = append(parameters, &value)
	}
	return parameters, list()
}

func integer(bytes string) int {
	n := 0
	for _, b := range []byte(bytes) {
		n = n<<8 | int(b)
	}
	return n
}

func signed(bytes string) int64 {
	if len(bytes) > 8 {
		return 0
	}
	shift := 64 - 8*len(bytes)
	return int64(uint64(integer(bytes))<<shift) >> shift
}
