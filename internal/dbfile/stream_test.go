package dbfile

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

func TestCSVPreservesQuotedLineEndings(t *testing.T) {
	names := []string{"first\r\nline", "second"}
	rows := [][]*string{
		{new("a\r\nb"), new("lf\ncr\rcrlf\r\n")},
		{new("\"quoted\"\r\n\",;\t\r\n"), new("\\N")},
		{new("\r\r\n\r\n\r\n"), nil},
		{new(""), new(strings.Repeat("a", 4093) + "\r\nb")},
		{new(strings.Repeat("\"\r\n", 4097)), new("tail\r")},
	}
	for _, sep := range []string{",", ";", "\t"} {
		var out bytes.Buffer
		opt := Options{Format: "csv", Delimiter: sep, Header: true}
		w, err := NewWriter(&out, names, opt)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if err = w.Write(row); err != nil {
				t.Fatal(err)
			}
		}
		if err = w.Finish(); err != nil {
			t.Fatal(err)
		}
		for _, src := range []io.Reader{bytes.NewReader(out.Bytes()), iotest.OneByteReader(bytes.NewReader(out.Bytes()))} {
			r, err := NewReader(src, opt)
			if err != nil || !reflect.DeepEqual(r.Columns, names) {
				t.Fatalf("%q header: %v", sep, err)
			}
			for i, want := range rows {
				got, err := r.Read()
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("%q row %d did not round-trip: %v", sep, i, err)
				}
			}
			if _, err = r.Read(); err != io.EOF {
				t.Fatalf("extra CSV row: %v", err)
			}
		}
	}
}

func TestCSVLegacyFormat(t *testing.T) {
	source := "id;name;notes\r\n1;中文;\"a\r\nb\"\n\r\n2;\"\";\\N\r\n3;\"\"\"\";\\\\N"
	want := [][]*string{
		{new("1"), new("中文"), new("a\r\nb")},
		{new("2"), new(""), nil},
		{new("3"), new("\""), new("\\N")},
	}
	r, err := NewReader(iotest.OneByteReader(strings.NewReader(source)), Options{Format: "csv", Delimiter: ";", Header: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range want {
		data, err := r.Read()
		if err != nil || !reflect.DeepEqual(row, data) {
			t.Fatalf("row %d: %v", i, err)
		}
	}
	if _, err = r.Read(); err != io.EOF {
		t.Fatal("invalid EOF", err)
	}
}

func TestJSONInvalidUTF8(t *testing.T) {
	for _, data := range []string{
		"\xff", "[\xff", "[{\"\xff\":1}]", "[{\"x\":\"a\xffb\"}]",
		"[{\"x\":1},{\"x\":\"\xed\xa0\x80\"}]", "[{\"x\":1}]\xff",
		"[{\"x\":\"" + strings.Repeat("a", 65535) + "\xf0\x9f",
	} {
		for _, src := range []io.Reader{strings.NewReader(data), iotest.OneByteReader(strings.NewReader(data))} {
			r, err := NewReader(src, Options{Format: "json"})
			for err == nil {
				_, err = r.Read()
			}
			if err == io.EOF || !strings.Contains(err.Error(), "UTF-8") {
				t.Fatalf("invalid UTF-8 silently accepted or misreported: %.64q: %v", data, err)
			}
		}
	}
	valid := "汉🙂\uFFFD" + strings.Repeat("a", 4091) + "字"
	r, err := NewReader(iotest.OneByteReader(strings.NewReader("\ufeff[{\"字符\":\""+valid+"\"}]")), Options{Format: "json"})
	if err != nil {
		t.Fatal(err)
	}
	values, err := r.Read()
	if err != nil || *values[0] != valid {
		t.Fatalf("valid split UTF-8 rejected: %v", err)
	}
}

func TestJSONUnexpectedEndDuringLaterRow(t *testing.T) {
	for _, data := range []string{"[{\"x\":1},{\"x\":", "[{\"x\":1},{\"x\":  ", "[{\"x\":1},{\"x\":\"unfinished"} {
		r, err := NewReader(strings.NewReader(data), Options{Format: "json"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.Read(); err != nil {
			t.Fatal(err)
		}
		if _, err = r.Read(); err == nil || err == io.EOF {
			t.Fatalf("partial row treated as end of file: %q", data)
		}
	}
}

func TestJSONRecordSizeDoesNotDependOnDecoderReadAhead(t *testing.T) {
	for _, prefix := range []string{"", "{\"x\":1},"} {
		for _, extra := range []int{0, 1} {
			size := maxRecord + extra - len("{\"x\":\"\"}")
			data := "[" + prefix + "{\"x\":\"" + strings.Repeat("x", size) + "\"},{\"x\":\"" + strings.Repeat("y", 8192) + "\"}]"
			r, err := NewReader(strings.NewReader(data), Options{Format: "json"})
			for err == nil {
				_, err = r.Read()
			}
			if extra == 0 && err != io.EOF || extra != 0 && (err == io.EOF || !strings.Contains(err.Error(), "3 MiB")) {
				t.Fatal("unexpected object size result", prefix, extra, err)
			}
		}
	}
}

func TestJSONUTF16Escapes(t *testing.T) {
	for _, raw := range []string{`[{"x":"\uD800"}]`, `[{"\uDC00":"value"}]`, `[{"x":1},{"x":"\udccc"}]`, `[{"x":"\uD83D\u0041"}]`} {
		for _, input := range []io.Reader{strings.NewReader(raw), iotest.OneByteReader(strings.NewReader(raw))} {
			r, err := NewReader(input, Options{Format: "json"})
			for err == nil {
				_, err = r.Read()
			}
			if err == io.EOF {
				t.Fatalf("unpaired surrogate silently replaced: %s", raw)
			}
		}
	}
	for _, pad := range []int{0, 4084, 4085, 4086, 4090, 65522} {
		prefix := strings.Repeat("a", pad)
		input := `[{"x":"` + prefix + `\ud83D\uDE03\\uD800\uFFFD"}]`
		r, err := NewReader(iotest.OneByteReader(strings.NewReader(input)), Options{Format: "json"})
		if err != nil {
			t.Fatal(err)
		}
		row, err := r.Read()
		if err != nil || *row[0] != prefix+"😃\\uD800\uFFFD" {
			t.Fatal("valid surrogate or escaped text changed", pad, err)
		}
	}
}

func TestReaderHonorsCancellation(t *testing.T) {
	for _, format := range []string{"csv", "json"} {
		input := "1,2\n3,4\n"
		if format == "json" {
			input = `[{"a":1},{"a":2}]`
		}
		ctx, cancel := context.WithCancel(t.Context())
		r, err := NewReaderContext(ctx, strings.NewReader(input), Options{Format: format})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.Read(); !errors.Is(err, context.Canceled) {
			t.Fatal("buffered row ignored cancellation", format, err)
		}
		if _, err = NewReaderContext(ctx, strings.NewReader(input), Options{Format: format}); !errors.Is(err, context.Canceled) {
			t.Fatal("cancelled preview opened", format, err)
		}
	}
}

func TestCSVLimitsBeforeUnboundedInput(t *testing.T) {
	for _, input := range []string{
		strings.Repeat(",", maxRecord*2),
		"\"" + strings.Repeat("\r\n", maxRecord) + "\"",
	} {
		src := strings.NewReader(input)
		if _, err := NewReader(src, Options{Format: "csv"}); err == nil {
			t.Fatal("accepted excessive record")
		}
		if len(input)-src.Len() > maxRecord+(64<<10) {
			t.Fatal("read past a bounded record")
		}
	}
	// Separators inside a quoted field are part of its value.
	value := strings.Repeat(",", maxColumns*2)
	r, err := NewReader(strings.NewReader("\""+value+"\""), Options{Format: "csv"})
	if err != nil {
		t.Fatal(err)
	}
	row, err := r.Read()
	if err != nil || *row[0] != value {
		t.Fatal("quoted separators counted as columns")
	}
}

func TestWriterRejectsInvalidUTF8(t *testing.T) {
	for _, format := range []string{"csv", "json", "xlsx"} {
		opt := Options{Format: format, Header: true}
		if _, err := NewWriter(io.Discard, []string{"bad\xff"}, opt); err == nil {
			t.Fatal("invalid column name accepted")
		}
		w, err := NewWriter(io.Discard, []string{"value"}, opt)
		if err != nil {
			t.Fatal(err)
		}
		if err = w.Write([]*string{new("\xff")}); err == nil {
			t.Fatal("invalid output value accepted")
		}
	}
}
