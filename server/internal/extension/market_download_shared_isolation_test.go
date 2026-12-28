package extension

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestSharedDownloadIsolatesDistinctURLsOnSameDigestAndSize(t *testing.T) {
	data := bytes.Repeat([]byte("payload "), 2<<10)
	sum := ociSum(data)
	cache := t.TempDir()

	badStarted := make(chan struct{})
	releaseBad := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/broken.tar.gz":
			close(badStarted)
			<-releaseBad
			http.Error(w, "upstream broken", http.StatusInternalServerError)
		case "/good.tar.gz":
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	spec, err := ParseMarket(srv.URL + "/index.json")
	if err != nil {
		t.Fatal(err)
	}
	m := &Market{Spec: spec, Client: srv.Client(), Cache: cache}
	badPkg := &MarketPackage{URL: srv.URL + "/broken.tar.gz", SHA256: sum, Size: int64(len(data))}
	goodPkg := &MarketPackage{URL: srv.URL + "/good.tar.gz", SHA256: sum, Size: int64(len(data))}

	badErrCh := make(chan error, 1)
	go func() {
		_, _, err := m.Download(t.Context(), badPkg, t.TempDir())
		badErrCh <- err
	}()
	<-badStarted

	// While broken.tar.gz is in flight, a caller downloading the same digest/size from good.tar.gz must succeed independently.
	goodDone := make(chan error, 1)
	var goodFile string
	go func() {
		var err error
		goodFile, _, err = m.Download(t.Context(), goodPkg, t.TempDir())
		goodDone <- err
	}()

	// While broken.tar.gz is still blocked, good.tar.gz must succeed independently without waiting on it.
	select {
	case err := <-goodDone:
		if err != nil {
			close(releaseBad)
			t.Fatalf("healthy URL download failed while broken URL was in flight: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(releaseBad)
		t.Fatalf("healthy URL download blocked on broken URL fetch (err=%v)", <-goodDone)
	}
	close(releaseBad)
	if err := <-badErrCh; err == nil {
		t.Fatal("expected broken URL download to fail")
	}
	if got, err := os.ReadFile(goodFile); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("healthy download content mismatch: len=%d err=%v", len(got), err)
	}
}

func TestSharedDownloadIsolatesOCIFromNonOCIOnSameDigestAndSize(t *testing.T) {
	data := bytes.Repeat([]byte("oci-archive "), 2<<10)
	sum := ociSum(data)
	cache := t.TempDir()

	httpHalf := newHalfThenWait(t, data)
	httpMarket := httpHalf.market(t, cache)
	httpPkg := &MarketPackage{URL: httpHalf.srv.URL + "/not-a-tarball.zip", SHA256: sum, Size: int64(len(data))}

	manifest := ociTestManifest(t, data)
	ociSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/manifests/") {
			_, _ = w.Write(manifest)
			return
		}
		_, _ = w.Write(data)
	}))
	defer ociSrv.Close()
	ociURL, err := url.Parse(ociSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ociSpec, err := ParseMarket(httpHalf.srv.URL + "/index.json")
	if err != nil {
		t.Fatal(err)
	}
	ociMarket := &Market{Spec: ociSpec, Client: ociSrv.Client(), Cache: cache}
	ociPkg := &MarketPackage{
		URL:    "oci:" + ociURL.Host + "/example/ext@sha256:" + ociSum(manifest),
		SHA256: sum,
		Size:   int64(len(data)),
	}

	// Start the non-OCI HTTPS download (whose filename is /not-a-tarball.zip) and pause mid-stream.
	ctxHTTP, seenHTTP := downloadSeen(t.Context())
	httpDone := make(chan error, 1)
	go func() {
		_, _, err := httpMarket.Download(ctxHTTP, httpPkg, t.TempDir())
		httpDone <- err
	}()
	waitUntil(t, "non-OCI download to start", func() bool { return seenHTTP().Bytes > 0 })

	// Concurrently download the same digest/size via OCI; it must not coalesce onto the non-OCI fetch
	// or return a non-OCI filename (/not-a-tarball.zip) that violates ociTitle.
	ociRes := make(chan struct {
		name string
		err  error
	}, 1)
	go func() {
		_, name, err := ociMarket.Download(t.Context(), ociPkg, t.TempDir())
		ociRes <- struct {
			name string
			err  error
		}{name, err}
	}()

	// OCI download must complete independently while the non-OCI HTTPS download is still paused mid-stream.
	var res struct {
		name string
		err  error
	}
	select {
	case res = <-ociRes:
	case <-time.After(2 * time.Second):
		close(httpHalf.release)
		t.Fatalf("OCI download blocked on non-OCI HTTPS fetch")
	}
	close(httpHalf.release)
	if err := <-httpDone; err != nil {
		t.Fatalf("HTTP download failed: %v", err)
	}
	if res.err != nil {
		t.Fatalf("OCI download failed: %v", res.err)
	}
	if !ociTitle.MatchString(res.name) {
		t.Fatalf("OCI download inherited non-OCI filename %q violating ociTitle contract", res.name)
	}
}

func TestSharedDownloadIsolatesTokenCredentials(t *testing.T) {
	data := bytes.Repeat([]byte("private "), 2<<10)
	sum := ociSum(data)
	cache := t.TempDir()

	unauthStarted := make(chan struct{})
	releaseUnauth := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			close(unauthStarted)
			<-releaseUnauth
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	spec, err := ParseMarket(srv.URL + "/index.json")
	if err != nil {
		t.Fatal(err)
	}
	pkg := &MarketPackage{URL: srv.URL + "/private.tar.gz", SHA256: sum, Size: int64(len(data))}
	unauthMarket := &Market{Spec: spec, Client: srv.Client(), Cache: cache}
	authMarket := &Market{Spec: spec, Client: srv.Client(), Cache: cache, Token: "secret-token"}

	unauthErr := make(chan error, 1)
	go func() {
		_, _, err := unauthMarket.Download(t.Context(), pkg, t.TempDir())
		unauthErr <- err
	}()
	<-unauthStarted

	authErr := make(chan error, 1)
	go func() {
		_, _, err := authMarket.Download(t.Context(), pkg, t.TempDir())
		authErr <- err
	}()

	// Authenticated download must complete independently while unauthenticated download is still blocked.
	select {
	case err := <-authErr:
		if err != nil {
			close(releaseUnauth)
			t.Fatalf("authenticated download failed while unauthenticated download was in flight: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(releaseUnauth)
		t.Fatalf("authenticated download blocked on unauthenticated fetch (err=%v)", <-authErr)
	}

	close(releaseUnauth)
	if err := <-unauthErr; err == nil {
		t.Fatal("expected unauthenticated download to fail with 401")
	}
}

func TestCachedIgnoresPartFilesAndHandlesGlobMetacharacters(t *testing.T) {
	sum := strings.Repeat("a", 64)

	t.Run("ignores_part_files", func(t *testing.T) {
		base := t.TempDir()
		part := filepath.Join(base, sum+"-aaa.tar.gz.part")
		if err := os.WriteFile(part, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		if gotFile, gotName := cached(base, sum); gotFile != "" || gotName != "" {
			t.Fatalf("cached() returned in-progress .part file: file=%q name=%q", gotFile, gotName)
		}
		done := filepath.Join(base, sum+"-zzz.tar.gz")
		if err := os.WriteFile(done, []byte("complete"), 0o600); err != nil {
			t.Fatal(err)
		}
		gotFile, gotName := cached(base, sum)
		if gotFile != done || gotName != "zzz.tar.gz" {
			t.Fatalf("cached() = (%q, %q), want (%q, %q)", gotFile, gotName, done, "zzz.tar.gz")
		}
	})

	t.Run("glob_metacharacters_in_cache_dir", func(t *testing.T) {
		base := filepath.Join(t.TempDir(), "cache-[v1]")
		if err := os.MkdirAll(base, 0o700); err != nil {
			t.Fatal(err)
		}
		done := filepath.Join(base, sum+"-zzz.tar.gz")
		if err := os.WriteFile(done, []byte("complete"), 0o600); err != nil {
			t.Fatal(err)
		}
		gotFile, gotName := cached(base, sum)
		if gotFile != done || gotName != "zzz.tar.gz" {
			t.Fatalf("cached() = (%q, %q), want (%q, %q)", gotFile, gotName, done, "zzz.tar.gz")
		}
	})
}

func TestSharedFetchKeyAndCachedInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		mk := func(label string) (*Market, *MarketPackage, *ociReference) {
			cache := rapid.SampledFrom([]string{"/tmp/c1", "/tmp/c1/", "/tmp/c2"}).Draw(rt, label+"Cache")
			sha := rapid.SampledFrom([]string{strings.Repeat("a", 64), strings.Repeat("A", 64), strings.Repeat("b", 64)}).Draw(rt, label+"SHA")
			size := rapid.SampledFrom([]int64{100, 200}).Draw(rt, label+"Size")
			isOCI := rapid.Bool().Draw(rt, label+"OCI")
			pkgURL := rapid.SampledFrom([]string{"https://a.example/x.tar.gz", "https://b.example/x.tar.gz", "rel/pkg.tar.gz"}).Draw(rt, label+"URL")
			specURL := rapid.SampledFrom([]string{"https://m1.example/index.json", "https://m2.example/index.json"}).Draw(rt, label+"Spec")
			mirror := rapid.SampledFrom([]string{"", "mirror.example"}).Draw(rt, label+"Mirror")
			token := rapid.SampledFrom([]string{"", "tok-1", "tok-2"}).Draw(rt, label+"Token")

			m := &Market{
				Spec:           MarketSpec{Kind: "https", URL: specURL},
				Cache:          cache,
				RegistryMirror: mirror,
				Token:          token,
			}
			pkg := &MarketPackage{URL: pkgURL, SHA256: sha, Size: size}
			var oci *ociReference
			if isOCI {
				oci = &ociReference{registry: "reg.example", repository: "org/ext", digest: "sha256:" + strings.ToLower(sha)}
			}
			return m, pkg, oci
		}

		m1, p1, o1 := mk("a")
		m2, p2, o2 := mk("b")
		k1 := sharedFetchKey(m1, p1, o1)
		k2 := sharedFetchKey(m2, p2, o2)

		sameContract := filepath.Clean(m1.Cache) == filepath.Clean(m2.Cache) &&
			strings.EqualFold(p1.SHA256, p2.SHA256) &&
			p1.Size == p2.Size &&
			(o1 != nil) == (o2 != nil) &&
			p1.URL == p2.URL &&
			m1.Spec.String() == m2.Spec.String() &&
			m1.RegistryMirror == m2.RegistryMirror &&
			m1.Token == m2.Token

		if (k1 == k2) != sameContract {
			rt.Fatalf("sharedFetchKey equality mismatch: k1==k2 is %v, sameContract is %v", k1 == k2, sameContract)
		}
		if m1.Token != "" && strings.Contains(k1.tokenHash, m1.Token) {
			rt.Fatalf("plaintext token leaked into fetchKey.tokenHash")
		}
	})
}
