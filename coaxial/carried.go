// What the proxy part carried, summed for the launcher's record of the VPN servers (record.go). Three sums,
// kept by the counting that viewWatch already does for the log of live MPEG-TS readers: seconds of video handed
// to players (by the stream's own clock), how often delivery to a player fell more than 2 s behind real time,
// and the longest wait for video. The launcher takes them over the inside socket (/carried) and they start again
// from zero. They are a record only: nothing about what is sent, or when, or which VPN server is used, depends
// on them.
package main

import "sync/atomic"

const carriedBehindS = 2.0 // delivery this many seconds behind real time is counted

var carriedMS, carriedBehind, carriedWaitMS atomic.Int64

// carriedWait keeps the longest wait for video seen since the sums were last taken.
func carriedWait(seconds float64) {
	ms := int64(seconds * 1000)
	for {
		old := carriedWaitMS.Load()
		if ms <= old || carriedWaitMS.CompareAndSwap(old, ms) {
			return
		}
	}
}

// carriedTake: the sums since the last call, which start again from zero.
func carriedTake() carried {
	return carried{Video: float64(carriedMS.Swap(0)) / 1000, Behind: int(carriedBehind.Swap(0)), Wait: float64(carriedWaitMS.Swap(0)) / 1000}
}
