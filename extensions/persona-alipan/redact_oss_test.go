package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestRedactOSSV4QueryAndXMLCredentials(t *testing.T) {
	in := "https://bucket.oss-cn-hangzhou.aliyuncs.com/key" +
		"?x-oss-credential=CREDSECRET&x-oss-signature=SIGSECRET" +
		"&x-oss-security-token=TOKSECRET&x-oss-date=20261228T000000Z" +
		"&x-oss-expires=60&x-oss-signature-version=OSS4-HMAC-SHA256"
	out := redactOutput(in)
	for _, leak := range []string{"CREDSECRET", "SIGSECRET", "TOKSECRET"} {
		if strings.Contains(out, leak) {
			t.Fatalf("OSS V4 query credential %q leaked: %s", leak, out)
		}
	}
	for _, keep := range []string{
		"x-oss-date=20261228T000000Z",
		"x-oss-expires=60",
		"x-oss-signature-version=OSS4-HMAC-SHA256",
	} {
		if !strings.Contains(out, keep) {
			t.Fatalf("non-secret OSS V4 parameter %q was altered: %s", keep, out)
		}
	}

	xml := `<Error><Code>SignatureDoesNotMatch</Code>` +
		`<OSSAccessKeyId>AKIDSECRET</OSSAccessKeyId>` +
		`<SignatureProvided>SIGXMLSECRET</SignatureProvided>` +
		`<SecurityToken>TOKXMLSECRET</SecurityToken>` +
		`<Message>denied</Message></Error>`
	xout := redactOutput(xml)
	for _, leak := range []string{"AKIDSECRET", "SIGXMLSECRET", "TOKXMLSECRET"} {
		if strings.Contains(xout, leak) {
			t.Fatalf("XML credential %q leaked: %s", leak, xout)
		}
	}
	for _, keep := range []string{
		"<Code>SignatureDoesNotMatch</Code>",
		"<Message>denied</Message>",
		"<OSSAccessKeyId>[REDACTED]</OSSAccessKeyId>",
		"<SignatureProvided>[REDACTED]</SignatureProvided>",
		"<SecurityToken>[REDACTED]</SecurityToken>",
	} {
		if !strings.Contains(xout, keep) {
			t.Fatalf("redacted XML missing %q: %s", keep, xout)
		}
	}
}

func TestPutPartTransportErrorStripsSignedURLQuery(t *testing.T) {
	c := newWebClient(&tokenStore{path: filepath.Join(t.TempDir(), "t.json")})
	c.http = &http.Client{Transport: redirectRoundTripper(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial failed")
	})}
	signed := "https://oss.example.com/bucket/key" +
		"?x-oss-credential=CREDSECRET&x-oss-signature=SIGSECRET" +
		"&x-oss-security-token=TOKSECRET"
	err := c.putPart(context.Background(), signed, []byte("x"))
	if err == nil {
		t.Fatal("putPart succeeded with failing transport")
	}
	msg := err.Error()
	for _, leak := range []string{"CREDSECRET", "SIGSECRET", "TOKSECRET"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("transport error leaked signed URL credential %q: %s", leak, msg)
		}
	}
	var ue *url.Error
	if !errors.As(err, &ue) {
		t.Fatalf("transport error lost *url.Error chain: %T %v", err, err)
	}
	if strings.Contains(ue.URL, "SIGSECRET") {
		t.Fatalf("url.Error still carries signed query: %s", ue.URL)
	}
}
