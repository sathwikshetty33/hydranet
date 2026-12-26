package postgres

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers/sqldata"
)

func TestBinaryValues(t *testing.T) {
	for _, c := range []struct {
		kind        sqldata.Type
		value, want string
	}{
		{sqldata.Int, "-2", "fffffffe"},
		{sqldata.Bool, "t", "01"},
		{sqldata.Timestamp, "2000-01-01 00:00:01", "00000000000f4240"},
		{sqldata.Numeric, "12345.67", "0003000100000002" + "000109291a2c"},
		{sqldata.Numeric, "-0.5", "0002000040000001" + "00001388"},
	} {
		if got := fmt.Sprintf("%x", inBinary(c.kind, c.value)); got != c.want {
			t.Errorf("%s: %s, want %s", c.value, got, c.want)
		}
	}
}

func TestTypedColumnsAndNull(t *testing.T) {
	const settings = `{"tables": {"t": {"columns": ["id int", "at timestamp"], "rows": [["7", ""]]}}}`
	bind := message('B', "\x00\x00\x00\x00\x00\x00\x00\x01\x00\x01") // all results in binary
	_, text, _ := talk(t, settings, login+message('P', "\x00SELECT * FROM t\x00\x00\x00")+bind+message('D', "P\x00")+message('E', "\x00\x00\x00\x00\x00")+message('S')+bye)
	if !strings.Contains(text, "\x00\x02\x00\x00\x00\x04\x00\x00\x00\x07\xff\xff\xff\xff") {
		t.Errorf("%q", text)
	}
}

func TestBinaryParameters(t *testing.T) {
	for _, c := range []struct {
		kind        int
		value, want string
	}{
		{16, "\x01", "true"},
		{701, "\x40\x2d\x00\x00\x00\x00\x00\x00", "14.5"},
		{700, "\xbf\x80\x00\x00", "-1"},
		{1082, "\x00\x00\x00\x1f", "2000-02-01"},
		{1184, string(inBinary(sqldata.Timestamp, "2026-10-01 08:00:00")), "2026-10-01 08:00:00"},
		{1700, string(numeric("14.50")), "14.50"},
		{1700, string(numeric("-120000.0625")), "-120000.0625"},
		{1700, "\x00\x01\xff\xff\x00\x00\x00\x02\x01\xf4", "0.05"},
		{1700, "\x00\x00\x00\x00\x00\x00\x00\x00", "0"},
		{1700, "\x00\x00\x00\x00\xc0\x00\x00\x00", ""},
		{17, "x", ""},
	} {
		if got, _ := fromBinary(c.kind, c.value); got != c.want {
			t.Errorf("type %d, %q: got %q, want %q", c.kind, c.value, got, c.want)
		}
	}
}

func TestParameters(t *testing.T) {
	const settings = `{"tables": {"t": {"columns": ["id int", "name"], "rows": [["7", "ann"], ["8", "bob"]]}}}`
	for name, c := range map[string][2]string{ // types of the statement; formats and value of the parameter
		"text":   {"\x00\x00", "\x00\x00\x00\x01\x00\x00\x00\x018"},
		"binary": {"\x00\x01\x00\x00\x00\x15", "\x00\x01\x00\x01\x00\x01\x00\x00\x00\x02\x00\x08"},
	} {
		kinds, text, _ := talk(t, settings, login+message('P', "\x00SELECT name FROM t WHERE id = $1\x00"+c[0])+message('B', "\x00\x00"+c[1]+"\x00\x00")+
			message('E', "\x00\x00\x00\x00\x00")+message('S')+bye)
		if kinds != "RRZI"+"12DCZI" || !strings.Contains(text, "bob") {
			t.Errorf("%s: %s %q", name, kinds, text)
		}
	}
}

func FuzzReadBind(f *testing.F) {
	f.Add("\x00\x01\x00\x01\x00\x01\x00\x00\x00\x02\x00\x08\x00\x00", "\x00\x00\x00\x15")
	f.Fuzz(func(_ *testing.T, body, types string) { readBind(body, types) })
}
