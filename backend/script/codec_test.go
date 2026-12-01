package script

import (
	"fmt"
	"sync"
	"testing"
)

// TestCodec exercises the encode/decode/hash/hmac/jwt/random toolkit.
func TestCodec(t *testing.T) {
	var mu sync.Mutex
	var got map[string]interface{}
	emit := func(name string, data map[string]interface{}) error {
		mu.Lock()
		defer mu.Unlock()
		got = data
		return nil
	}

	script := `
		var r = {};
		r.b64url = encode.base64url('hi');
		r.b64urlRound = decode.base64url(encode.base64url('héllo'));
		r.sha256abc = hash.sha256('abc');
		r.hmacLen = hmac.sha256('key', 'msg').length;
		r.hmacDet = hmac.sha256('key', 'msg') === hmac.sha256('key', 'msg');
		r.hmacB64Len = hmac.sha256('key', 'msg', 'base64').length > 0;
		r.gzipRound = decode.gzip(encode.gzip('the quick brown fox'));
		r.deflateRound = decode.deflate(encode.deflate('deflate me'));
		r.form = encode.form({ a: '1', b: 'two' });
		var f = decode.form('a=1&b=two&b=three');
		r.formA = f.a;
		r.formBArr = Array.isArray(f.b) ? f.b.length : 0;
		var tok = encode.base64url('{"alg":"HS256"}') + '.' + encode.base64url('{"sub":"123"}') + '.xxx';
		var jd = jwt.decode(tok);
		r.jwtSub = jd.payload.sub;
		r.uuidLen = random.uuid().length;
		r.randHexLen = random.bytes(16, 'hex').length;
		r.b32 = encode.base32('foo');
		r.htmlRound = decode.html(encode.html('<b>&"x"</b>'));
		emitEvent('campaign_recipient_submitted_data', r);
	`

	r := newTestRunner()
	r.run(Job{ScriptID: "codec", Script: script, Emit: emit})

	mu.Lock()
	defer mu.Unlock()
	if got == nil {
		t.Fatalf("codec script emitted nothing")
	}
	want := map[string]string{
		"b64url":       "aGk",
		"b64urlRound":  "héllo",
		"sha256abc":    "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
		"hmacLen":      "64",
		"hmacDet":      "true",
		"hmacB64Len":   "true",
		"gzipRound":    "the quick brown fox",
		"deflateRound": "deflate me",
		"form":         "a=1&b=two",
		"formA":        "1",
		"formBArr":     "2",
		"jwtSub":       "123",
		"uuidLen":      "36",
		"randHexLen":   "32",
		"b32":          "MZXW6===",
		"htmlRound":    `<b>&"x"</b>`,
	}
	for k, w := range want {
		if g := fmt.Sprint(got[k]); g != w {
			t.Errorf("codec %s = %q, want %q", k, g, w)
		}
	}
}
