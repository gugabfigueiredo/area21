package lab

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gugabfigueiredo/area21/internal/lights"
)

func TestParseTestCases_During(t *testing.T) {
	const (
		two   = "parts: {chain: bitcoind, shop-node: lnd, wallet-node: lnd, relay: strfry}\nfor: 1m\ncases:\n  - name: a - should b\n"
		end   = "    app: [{pay: 21}]\n    expected: {paid: 1, believed-paid: 1, worst-light: danger}\n"
		hub   = "    add: [{part: alby-hub}]\n"
		hubs  = "    wallet: hub-2\n    add: [{part: alby-hub}, {part: lnd, name: lnd-2}, {part: alby-hub, name: hub-2, node: lnd-2}]\n"
		where = `invalid test file: case 1 ("a - should b"): during `
	)
	for _, tc := range []struct {
		name           string
		input          string
		expectedOutput []PlannedOutage
		expectedError  string
	}{
		{name: "parts by their job - should find their names", input: hub + "    during: [{at: 5s, stop: wallet, for: 3s}, {stop: chain, for: 1s}]\n", expectedOutput: []PlannedOutage{{Part: "alby-hub", At: 5 * time.Second, For: 3 * time.Second}, {Part: "bitcoind", For: time.Second}}},
		{name: "relay - should refuse, because a21 listens there", input: hub + "    during: [{at: 5s, stop: relay, for: 3s}]\n", expectedError: where + "1: invalid parts: a21 learns from strfry what happens in the lab, so it could not judge a case in which that is away"},
		{name: "node of the shop - should refuse, because a21 asks it", input: hub + "    during: [{at: 5s, stop: lnd-shop, for: 3s}]\n", expectedError: where + "1: invalid parts: a21 learns from lnd-shop what happens in the lab, so it could not judge a case in which that is away"},
		{name: "node behind the wallet - should refuse, because a21 asks it", input: hub + "    during: [{at: 5s, stop: wallet-node, for: 3s}]\n", expectedError: where + "1: invalid parts: a21 learns from lnd what happens in the lab, so it could not judge a case in which that is away"},
		{name: "part by its name - should take it", input: hubs + "    during: [{at: 5s, stop: hub-2, for: 3s}]\n", expectedOutput: []PlannedOutage{{Part: "hub-2", At: 5 * time.Second, For: 3 * time.Second}}},
		{name: "same part twice in a row - should allow it", input: hub + "    during: [{at: 8s, stop: wallet, for: 1s}, {at: 5s, stop: wallet, for: 3s}]\n", expectedOutput: []PlannedOutage{{Part: "alby-hub", At: 8 * time.Second, For: time.Second}, {Part: "alby-hub", At: 5 * time.Second, For: 3 * time.Second}}},
		{name: "part that is away already - should refuse", input: hub + "    during: [{at: 5s, stop: wallet, for: 9s}, {at: 6s, stop: alby-hub, for: 1s}]\n", expectedError: where + "2: alby-hub is stopped already after 6s"},
		{name: "nothing to stop - should ask for it", input: hub + "    during: [{at: 5s, for: 3s}]\n", expectedError: where + "1: stop names the part to stop, or its job, such as wallet"},
		{name: "part that is not there - should list those that are", input: hub + "    during: [{at: 5s, stop: zap, for: 3s}]\n", expectedError: where + `1: no such part in the lab: the case has no part "zap" (it has: bitcoind, lnd-shop, lnd, strfry, alby-hub, app)`},
		{name: "job that two parts do - should ask which one", input: hubs + "    during: [{at: 5s, stop: wallet, for: 3s}]\n", expectedError: where + "1: invalid parts: several parts do the job wallet; name one of alby-hub, hub-2"},
		{name: "app under test - should refuse", input: hub + "    during: [{at: 5s, stop: app, for: 3s}]\n", expectedError: where + "1: invalid parts: the app under test cannot be stopped, because its log would not show what it did before"},
		{name: "no length - should explain the form", input: hub + "    during: [{at: 5s, stop: wallet}]\n", expectedError: where + "1: it has the form {at: 5s, stop: wallet, for: 3s}, and for is how long alby-hub stays away"},
		{name: "time before the start - should explain the form", input: hub + "    during: [{at: -5s, stop: wallet, for: 3s}]\n", expectedError: where + "1: it has the form {at: 5s, stop: wallet, for: 3s}, and for is how long alby-hub stays away"},
		{name: "back only when the case is over - should refuse", input: hub + "    during: [{at: 50s, stop: wallet, for: 10s}]\n", expectedError: where + "1: alby-hub is started again after 1m0s, and the case ends after 1m0s"},
		{name: "unknown field - should name it", input: hub + "    during: [{at: 5s, start: wallet, for: 3s}]\n", expectedError: "invalid test file: yaml: unmarshal errors:\n  line 6: field start not found in type lab.outageFile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cases, err := ParseTestCases([]byte(two + tc.input + end))
			if tc.expectedError != "" {
				require.EqualError(t, err, tc.expectedError)
				assert.Nil(t, cases)
				return
			}
			require.NoError(t, err)
			require.Len(t, cases, 1)
			assert.Equal(t, tc.expectedOutput, cases[0].During)
		})
	}
}

func TestRunOutages(t *testing.T) {
	sec := func(n int) time.Duration { return time.Duration(n) * time.Second }
	first := PlannedOutage{Part: "alby-hub", At: sec(5), For: sec(3)}
	for _, tc := range []struct {
		name            string
		outages         []PlannedOutage
		stopErr         error
		slowStart       bool
		startErr        error
		forgets         bool
		expectedCalls   []string
		expectedNotices []string
		expectedSeen    [][2]time.Duration
		expectedError   string
	}{
		{name: "no outages - should do nothing"},
		{
			name: "one ends when the next begins - should keep the order of time", outages: []PlannedOutage{{Part: "strfry", At: sec(8), For: sec(1)}, first},
			expectedCalls:   []string{"stop alby-hub in a21-t", "start alby-hub in a21-t", "stop strfry in a21-t", "start strfry in a21-t"},
			expectedNotices: []string{"5s stopping alby-hub", "8s starting alby-hub again", "8s stopping strfry", "9s starting strfry again"},
			expectedSeen:    [][2]time.Duration{{sec(8), sec(9)}, {sec(5), sec(8)}},
		},
		{name: "stop refused - should not go on", outages: []PlannedOutage{first}, stopErr: errors.New("refused"), expectedCalls: []string{"stop alby-hub in a21-t"}, expectedNotices: []string{"5s stopping alby-hub"}, expectedSeen: [][2]time.Duration{{sec(5), 0}}, expectedError: "refused"},
		{name: "part crashes on its start - should go on without it", outages: []PlannedOutage{first, {Part: "alby-hub", At: sec(20), For: sec(1)}}, startErr: fmt.Errorf("start: %w", partFailure{errors.New("alby-hub keeps crashing\nlog")}), expectedCalls: []string{"stop alby-hub in a21-t", "start alby-hub in a21-t"}, expectedNotices: []string{"5s stopping alby-hub", "8s starting alby-hub again", "8s alby-hub does not run again: start: alby-hub keeps crashing"}, expectedSeen: [][2]time.Duration{{sec(5), 0}, {0, 0}}},
		{name: "cluster refuses the start - should not blame the part", outages: []PlannedOutage{first}, startErr: errors.New("start alby-hub: refused"), expectedCalls: []string{"stop alby-hub in a21-t", "start alby-hub in a21-t"}, expectedNotices: []string{"5s stopping alby-hub", "8s starting alby-hub again"}, expectedSeen: [][2]time.Duration{{sec(5), 0}}, expectedError: "start alby-hub: refused"},
		{name: "lab itself fails on the start - should end the run", outages: []PlannedOutage{first}, startErr: fmt.Errorf("%w: %w", ErrLabFault, partFailure{errors.New("x")}), expectedCalls: []string{"stop alby-hub in a21-t", "start alby-hub in a21-t"}, expectedNotices: []string{"5s stopping alby-hub", "8s starting alby-hub again"}, expectedSeen: [][2]time.Duration{{sec(5), 0}}, expectedError: "the lab itself failed: x"},
		{name: "part without a volume - should say that it forgets", outages: []PlannedOutage{first}, forgets: true, expectedCalls: []string{"stop alby-hub in a21-t", "start alby-hub in a21-t"}, expectedNotices: []string{"5s stopping alby-hub", "5s alby-hub keeps its data in memory only, so it comes back without it", "8s starting alby-hub again"}, expectedSeen: [][2]time.Duration{{sec(5), sec(8)}}},
		{name: "case ends during the start - should leave the outage without its end", outages: []PlannedOutage{first}, slowStart: true, expectedCalls: []string{"stop alby-hub in a21-t", "start alby-hub in a21-t"}, expectedNotices: []string{"5s stopping alby-hub", "8s starting alby-hub again"}, expectedSeen: [][2]time.Duration{{sec(5), 0}}},
		{name: "case ends before the outage - should not touch the part", outages: []PlannedOutage{{Part: "alby-hub", At: sec(70), For: sec(1)}}, expectedSeen: [][2]time.Duration{{0, 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				bench, began := &fakeBench{stopErr: tc.stopErr, slowStart: tc.slowStart, startErr: tc.startErr, forgets: tc.forgets}, time.Now()
				since := func(at time.Time) time.Duration {
					if at.IsZero() {
						return 0
					}
					return at.Sub(began)
				}
				var notices []string
				seen, err := runOutages(ctx, bench, "a21-t", tc.outages, func(text string) { notices = append(notices, time.Since(began).String()+" "+text) })
				if tc.expectedError != "" {
					require.EqualError(t, err, tc.expectedError)
				} else {
					require.NoError(t, err)
				}
				var output [][2]time.Duration
				for _, one := range seen {
					output = append(output, [2]time.Duration{since(one.from), since(one.to)})
				}
				assert.Equal(t, tc.expectedSeen, output)
				assert.Equal(t, tc.expectedCalls, bench.calls)
				assert.Equal(t, tc.expectedNotices, notices)
			})
		})
	}
}

func TestRunOutages_SlowStopThenBroken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began, broken := time.Now(), partFailure{errors.New("it crashes")}
		at := func(n int) time.Time { return began.Add(time.Duration(n) * time.Second) }
		output, err := runOutages(t.Context(), &fakeBench{stopTakes: 2 * time.Second, startErr: broken}, "a21-t", []PlannedOutage{
			{Part: "alby-hub", At: 5 * time.Second, For: 3 * time.Second}, {Part: "alby-hub", At: 20 * time.Second, For: time.Second},
		}, func(string) {})
		require.NoError(t, err)
		assert.Equal(t, []outageSeen{{from: at(5), gone: at(7), failed: broken}, {alone: true}}, output)
	})
}

func TestTestCase_OutageDoubts(t *testing.T) {
	began := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return began.Add(time.Duration(n) * time.Second) }
	away := []outageSeen{{from: at(5), gone: at(6), to: at(9)}}
	const notMet = "the app was not in the middle of a purchase while alby-hub was away, so the outage may not have mattered to it"
	pays := func(hash string, from, to int) observation {
		p := lights.Payment{Hash: hash, State: lights.UnderWay, Started: at(from)}
		if to > 0 {
			p.State, p.Ended = lights.Succeeded, at(to)
		}
		return observation{outages: away, progress: Progress{Purchases: []Purchase{{Number: 1, Invoice: "h1", Asked: at(1), Over: at(20)}}}, summary: WatchSummary{Payments: []lights.Payment{p}}}
	}
	const noneHung = "no payment of the app was under way while alby-hub was stopped after 5s"
	for _, tc := range []struct {
		name           string
		holds          bool
		pause          time.Duration
		seen           observation
		expectedOutput []string
	}{
		{name: "payment hangs over the outage - should have no doubt", seen: observation{outages: away, progress: Progress{Purchases: []Purchase{{Number: 1, Asked: at(1), Over: at(20)}}}}},
		{name: "payment without an end - should count as one that hangs", seen: observation{outages: away, progress: Progress{Purchases: []Purchase{{Number: 1, Asked: at(1)}}}}},
		{name: "purchase over before - should doubt", seen: observation{outages: away, progress: Progress{Purchases: []Purchase{{Number: 1, Asked: at(1), Over: at(5)}}}}, expectedOutput: []string{notMet}},
		{name: "purchase begins after - should doubt", seen: observation{outages: away, progress: Progress{Purchases: []Purchase{{Number: 1, Asked: at(9), Over: at(12)}}}}, expectedOutput: []string{notMet}},
		{name: "nothing bought - should doubt", seen: observation{outages: away}, expectedOutput: []string{notMet}},
		{name: "second purchase hangs - should have no doubt", seen: observation{outages: away, progress: Progress{Purchases: []Purchase{{Number: 1, Asked: at(1), Over: at(2)}, {Number: 2, Asked: at(3), Over: at(20)}}}}},
		{name: "first payment asked for while the part was away - should doubt the order", seen: observation{outages: away, progress: Progress{Purchases: []Purchase{{Number: 1, Asked: at(6), Over: at(20)}}}}, expectedOutput: []string{"alby-hub was stopped before the app asked for its first payment, and the case plans it the other way round; stop it later with at"}},
		{name: "app that was to pay later than that - should have no doubt", pause: 10 * time.Second, seen: observation{outages: away, progress: Progress{Purchases: []Purchase{{Number: 1, Asked: at(6), Over: at(20)}}}}},
		{name: "first payment asked for at the same moment as planned - should have no doubt", pause: 5 * time.Second, seen: observation{outages: away, progress: Progress{Purchases: []Purchase{{Number: 1, Asked: at(6), Over: at(20)}}}}},
		{name: "shop holds the payment - should have no doubt", holds: true, seen: pays("h1", 2, 15)},
		{name: "payment still under way at the end - should have no doubt", holds: true, seen: pays("h1", 2, 0)},
		{name: "payment begins after the stop - should doubt", holds: true, seen: pays("h1", 6, 15), expectedOutput: []string{noneHung}},
		{name: "money taken before the stop - should doubt", holds: true, seen: pays("h1", 2, 5), expectedOutput: []string{noneHung}},
		{name: "money taken while the part was stopping - should doubt", holds: true, seen: pays("h1", 2, 6), expectedOutput: []string{noneHung}},
		{name: "payment of a neighbour hangs - should doubt", holds: true, seen: pays("h9", 2, 15), expectedOutput: []string{noneHung}},
		{name: "part does not start again - should say why", seen: observation{outages: []outageSeen{{from: at(5), failed: errors.New("it crashes\nlog")}}}, expectedOutput: []string{"alby-hub did not run again after it was stopped, and was left alone from then on: it crashes"}},
		{name: "left alone after an outage before - should not say it again", seen: observation{outages: []outageSeen{{alone: true}}}},
		{name: "never stopped - should say so", seen: observation{outages: []outageSeen{{}}}, expectedOutput: []string{"alby-hub was never stopped after 5s, so the trouble it stands for did not happen"}},
		{name: "run cut before any outage - should say so", expectedOutput: []string{"alby-hub was never stopped after 5s, so the trouble it stands for did not happen"}},
		{name: "not back at the end - should say so", seen: observation{outages: []outageSeen{{from: at(5)}}}, expectedOutput: []string{"alby-hub did not run again before the end; watch longer with for"}},
		{name: "log of the app not read - should leave that to its own doubt", seen: observation{outages: away, unread: errors.New("no")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			one := TestCase{During: []PlannedOutage{{Part: "alby-hub", At: 5 * time.Second, For: 3 * time.Second}}, pause: tc.pause}
			if tc.holds {
				one.present = members{{name: WaitingShop, role: RoleShop}}
			}
			assert.Equal(t, tc.expectedOutput, one.outageDoubts(tc.seen))
		})
	}
}

func TestRunCase_StopRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		one := TestCase{Parts: Parts{{Name: "strfry"}}, App: AddOptions{Part: "app"}, For: time.Minute, During: []PlannedOutage{{Part: "alby-hub", At: time.Second, For: time.Second}}}
		_, err := runCase(t.Context(), &fakeBench{stopErr: errors.New("refused")}, one, TestOptions{Report: func(Light) {}}, func(string) {})
		require.EqualError(t, err, "refused")
		assert.Equal(t, time.Second, time.Since(began), "should not wait for the end of the case")
	})
}
