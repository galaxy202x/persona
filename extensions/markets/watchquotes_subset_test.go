package main

import (
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"pgregory.net/rapid"
)

func TestOKXViewQuotesDifferentSymbolSetsDoNotStrandPending(t *testing.T) {
	prices := map[string]string{
		"BTC-USDT": "50000",
		"ETH-USDT": "3000",
		"SOL-USDT": "150",
	}

	t.Run("superset view does not strand pending behind narrower in-flight read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ethStarted := make(chan struct{})
			releaseETH := make(chan struct{})
			var ethBlocked atomic.Bool

			o := newOKX(okxBase)
			o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
				id := r.URL.Query().Get("instId")
				if id == "ETH-USDT" && ethBlocked.CompareAndSwap(false, true) {
					close(ethStarted)
					select {
					case <-releaseETH:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
				}
				return marketsResponse(http.StatusOK, `{"code":"0","data":[`+tickerJSON(id, "SPOT", prices[id], prices[id])+`]}`), nil
			})
			p := newPlugin(func(string, ...any) {})
			p.srcs = sources{o, stocks{}}

			type viewRes struct {
				qs   map[Ref]Quote
				errs map[string]error
			}
			pageDone := make(chan viewRes, 1)
			go func() {
				qs, errs := p.viewQuotes(t.Context(), nil, []Ref{{"okx", "ETH-USDT"}, {"us", "AAPL"}}, quotesFor)
				pageDone <- viewRes{qs, errs}
			}()
			<-ethStarted

			// Overview card requests benchmark BTC-USDT plus watchlist ETH-USDT while
			// page's narrower ETH-USDT read is still in flight.
			cardDone := make(chan viewRes, 1)
			go func() {
				qs, errs := p.viewQuotes(t.Context(), nil, []Ref{{"okx", "BTC-USDT"}, {"okx", "ETH-USDT"}, {"us", "AAPL"}}, quotesFor)
				cardDone <- viewRes{qs, errs}
			}()
			synctest.Wait()
			close(releaseETH)

			pr := <-pageDone
			cr := <-cardDone
			if pr.errs["okx"] != nil {
				t.Fatalf("page err = %v, want nil", pr.errs["okx"])
			}
			if cr.errs["okx"] != nil {
				t.Fatalf("card stranded with err = %v, want nil", cr.errs["okx"])
			}
			if _, ok := cr.qs[Ref{"okx", "BTC-USDT"}]; !ok {
				t.Fatalf("card missing BTC-USDT quote: %+v", cr.qs)
			}
			if _, ok := cr.qs[Ref{"okx", "ETH-USDT"}]; !ok {
				t.Fatalf("card missing ETH-USDT quote: %+v", cr.qs)
			}
		})
	})

	t.Run("subset view reuses wider in-flight read without stranding pending or leaking extras", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			var startedOnce sync.Once
			var reqs atomic.Int32

			o := newOKX(okxBase)
			o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
				reqs.Add(1)
				id := r.URL.Query().Get("instId")
				startedOnce.Do(func() { close(started) })
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				return marketsResponse(http.StatusOK, `{"code":"0","data":[`+tickerJSON(id, "SPOT", prices[id], prices[id])+`]}`), nil
			})
			p := newPlugin(func(string, ...any) {})
			p.srcs = sources{o, stocks{}}

			type viewRes struct {
				qs   map[Ref]Quote
				errs map[string]error
			}
			cardDone := make(chan viewRes, 1)
			go func() {
				qs, errs := p.viewQuotes(t.Context(), nil, []Ref{{"okx", "BTC-USDT"}, {"okx", "ETH-USDT"}, {"us", "AAPL"}}, quotesFor)
				cardDone <- viewRes{qs, errs}
			}()
			<-started

			pageDone := make(chan viewRes, 1)
			go func() {
				qs, errs := p.viewQuotes(t.Context(), nil, []Ref{{"okx", "ETH-USDT"}, {"us", "AAPL"}}, quotesFor)
				pageDone <- viewRes{qs, errs}
			}()
			synctest.Wait()
			close(release)

			cr := <-cardDone
			pr := <-pageDone
			if cr.errs["okx"] != nil {
				t.Fatalf("card err = %v, want nil", cr.errs["okx"])
			}
			if pr.errs["okx"] != nil {
				t.Fatalf("subset page stranded with err = %v, want nil", pr.errs["okx"])
			}
			if _, ok := pr.qs[Ref{"okx", "ETH-USDT"}]; !ok {
				t.Fatalf("subset page missing ETH-USDT: %+v", pr.qs)
			}
			if _, leaked := pr.qs[Ref{"okx", "BTC-USDT"}]; leaked {
				t.Fatalf("subset page received unrequested BTC-USDT: %+v", pr.qs)
			}
			if got := reqs.Load(); got != 2 {
				t.Fatalf("subset page triggered redundant OKX fetches: got %d requests, want 2", got)
			}
		})
	})
}

func TestOKXViewQuotesSymbolSetCoalescingProperty(t *testing.T) {
	universe := []string{"BTC-USDT", "ETH-USDT", "SOL-USDT", "XRP-USDT"}
	prices := map[string]string{
		"BTC-USDT": "50000",
		"ETH-USDT": "3000",
		"SOL-USDT": "150",
		"XRP-USDT": "2",
	}

	rapid.Check(t, func(rt *rapid.T) {
		mask1 := rapid.IntRange(1, (1<<len(universe))-1).Draw(rt, "mask1")
		mask2 := rapid.IntRange(1, (1<<len(universe))-1).Draw(rt, "mask2")

		var set1, set2 []string
		for i, sym := range universe {
			if mask1&(1<<i) != 0 {
				set1 = append(set1, sym)
			}
			if mask2&(1<<i) != 0 {
				set2 = append(set2, sym)
			}
		}
		isSubset := (mask2 &^ mask1) == 0

		var failMsg string
		synctest.Test(t, func(st *testing.T) {
			firstStarted := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			var reqs atomic.Int32

			o := newOKX(okxBase)
			o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
				reqs.Add(1)
				id := r.URL.Query().Get("instId")
				once.Do(func() { close(firstStarted) })
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				return marketsResponse(http.StatusOK, `{"code":"0","data":[`+tickerJSON(id, "SPOT", prices[id], prices[id])+`]}`), nil
			})
			p := newPlugin(func(string, ...any) {})
			p.srcs = sources{o, stocks{}}

			toRefs := func(syms []string) []Ref {
				out := make([]Ref, 0, len(syms)+1)
				for _, s := range syms {
					out = append(out, Ref{"okx", s})
				}
				return append(out, Ref{"us", "AAPL"})
			}

			type viewRes struct {
				qs   map[Ref]Quote
				errs map[string]error
			}
			res1Ch := make(chan viewRes, 1)
			go func() {
				qs, errs := p.viewQuotes(st.Context(), nil, toRefs(set1), quotesFor)
				res1Ch <- viewRes{qs, errs}
			}()
			<-firstStarted

			res2Ch := make(chan viewRes, 1)
			go func() {
				qs, errs := p.viewQuotes(st.Context(), nil, toRefs(set2), quotesFor)
				res2Ch <- viewRes{qs, errs}
			}()
			synctest.Wait()
			close(release)

			r1 := <-res1Ch
			r2 := <-res2Ch
			for label, res := range map[string]struct {
				vr   viewRes
				want []string
			}{
				"caller1": {r1, set1},
				"caller2": {r2, set2},
			} {
				if res.vr.errs["okx"] != nil {
					failMsg = label + " got okx error: " + res.vr.errs["okx"].Error()
					return
				}
				var gotOKX []string
				for ref := range res.vr.qs {
					if ref.Source == "okx" {
						gotOKX = append(gotOKX, ref.Symbol)
					}
				}
				slices.Sort(gotOKX)
				if !slices.Equal(gotOKX, res.want) {
					failMsg = label + " symbol set mismatch"
					return
				}
			}
			if isSubset && int(reqs.Load()) != len(set1) {
				failMsg = "subset caller did not coalesce onto superset in-flight read"
				return
			}
			o.mu.Lock()
			leaked := o.viewRead != nil
			o.mu.Unlock()
			if leaked {
				failMsg = "o.viewRead remained non-nil after reads completed"
			}
		})
		if failMsg != "" {
			rt.Fatal(failMsg)
		}
	})
}
