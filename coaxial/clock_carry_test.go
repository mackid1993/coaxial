package main

import "testing"

// pkt: one 188-byte TS packet on pid with a PCR (90 kHz units) and, as the start of a video PES, a PTS.
func clockTestPkt(pid int, pcr, pts int64) []byte {
	p := make([]byte, 188)
	p[0], p[1], p[2], p[3] = 0x47, 0x40|byte(pid>>8), byte(pid), 0x30 // start of a PES, adaptation field + payload
	p[4], p[5] = 7, 0x10                                              // adaptation field: 7 bytes, PCR present
	p[6], p[7], p[8], p[9] = byte(pcr>>25), byte(pcr>>17), byte(pcr>>9), byte(pcr>>1)
	p[10] = byte(pcr<<7)&0x80 | 0x7e
	e := p[12:]
	e[0], e[1], e[2], e[3] = 0, 0, 1, 0xe0 // video PES
	e[6], e[7], e[8] = 0x80, 0x80, 5       // MPEG-2 header, PTS only
	e[9] = 0x21
	writeTS(e[9:14], pts)
	for i := 26; i < 188; i++ {
		p[i] = 0xff
	}
	return p
}

func clockTestRead(p []byte) (pcr, pts int64) {
	pcr = int64(p[6])<<25 | int64(p[7])<<17 | int64(p[8])<<9 | int64(p[9])<<1 | int64(p[10])>>7
	return pcr, readTS(p[12+9 : 12+14])
}

// A 24/7 channel's next file starts its clock over in the middle of the connection: what is passed on carries
// on from where the old file stopped, and a stream whose clock never jumps is passed on byte for byte.
func TestClockCarriesOnAcrossFileChange(t *testing.T) {
	var c clockFix
	var in []byte
	for i := int64(0); i < 50; i++ { // the old file: 40 ms apart, from 1000 s
		in = append(in, clockTestPkt(256, (1000*90000+i*3600), (1000*90000+i*3600+9000))...)
	}
	orig := append([]byte(nil), in...)
	out := c.fix(in, 0)
	if string(out) != string(orig) {
		t.Fatalf("a stream whose clock runs on was changed")
	}
	sent := int64(len(out))
	var next []byte
	for i := int64(0); i < 50; i++ { // the new file: its clock starts over near zero
		next = append(next, clockTestPkt(256, (i*3600), (i*3600+9000))...)
	}
	out2 := c.fix(next, sent)
	out2 = append(out2, c.fix(nil, sent+int64(len(out2)))...)
	if len(out2)%188 != 0 || len(out2) == 0 {
		t.Fatalf("got %d bytes after the jump", len(out2))
	}
	lastPCR, _ := clockTestRead(orig[len(orig)-188:])
	for k := 0; k+188 <= len(out2); k += 188 {
		pcr, pts := clockTestRead(out2[k:])
		if d := tsDiff(pcr, lastPCR); d <= 0 || d > 2*90000 {
			t.Fatalf("packet %d after the jump: PCR moved %d (want a small step forward)", k/188, d)
		}
		if d := tsDiff(pts, pcr); d < 0 || d > 90000 {
			t.Fatalf("packet %d: PTS %d is not just ahead of PCR %d", k/188, pts, pcr)
		}
		lastPCR = pcr
	}
}
