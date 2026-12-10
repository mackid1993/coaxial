# AGENTS.md: buffering history and rules for changing Coaxial

Every time playback through Coaxial (and the proxies before it) buffered, froze, spun, looped or
dropped: the real cause, how it was found, the fix, and the rules that came out of it. Read it before
touching the stream path, anything on a timer, or the tests. Coaxial's job is narrow: pass the
provider's bytes on as they arrive, share one provider connection per channel, and send it all through
the VPN. It is a proxy, not a player (rule 19).

## Rules for anyone changing Coaxial

1. **Nothing talks to the provider or the VPN on a timer while anything plays or records.** No account
   reads, list downloads, server pings, speed tests or health checks that leave the box. Background work
   runs only when nothing plays, as rarely as the job allows (hourly is the default, never minutes),
   and the page says "when nothing is playing". Every build that broke this caused freezes or
   spinners that stopped the moment the work was removed. While something plays, and until nothing has
   played for the quiet spell (`quietSpell`, 10 minutes; the time right after a start counts as
   playing), nothing of Coaxial's own goes through the tunnel: only the streams and what the players
   themselves ask for. That holds for the status page too, however often a page or a tool asks for the
   status; there is no exception for it any more. A status poll every 5 minutes through an evening of
   viewing made ten look-ups of the exit address through the tunnel; five fell inside long silences of
   the live stream, two of them right before a spinner. Where the VPN comes out (address, city, country,
   network) is now read from gluetun's own record: gluetun looks its address up once each time its
   tunnel comes up, and the launcher reads that record over gluetun's control page inside the container
   (`tellWhere`) and hands it to the proxy part, once per coming up, with nothing sent through the
   tunnel. Only where there is no such record (a native build, a control page the user set up
   differently, a gluetun that does not answer the question) does Coaxial look the address up itself,
   and then only after the quiet spell, never because the VPN has just come up. The
   status page's ping to the VPN server (three small packets) goes whenever nothing plays, at once after a
   start too, and never while something plays (`pingFree`). Meanwhile the page shows the
   last answer and its age, or says the address is not known yet (`tunnelQuiet`, `whereAmI` in
   `status.go`). A known limit: gluetun's own checks of its tunnel still run while something plays (a
   ping every minute, a name look-up with an encrypted connection every 5 minutes, both through the
   tunnel). They are gluetun's, no setting of gluetun's turns them off, and Coaxial's restart of a dead
   tunnel depends on them. A native build's own check sends its test connection (to 1.1.1.1:443 or
   `HEALTH_TARGET_ADDRESS`) only after the quiet spell; while something plays or the spell runs it judges
   the tunnel by WireGuard's own counters (a handshake under 180 s old, data arriving), asks the proxy part
   (`/playing`, `quiet_s`) and never moves the tunnel while something plays (`native_vpn.go`). gluetun's own server-list updater is off by default and only on when the
   user sets `update_hours` (its daily DNS block-list download is off too, `DNS_UPDATE_PERIOD=0`, unless
   set under `vpn.extra`). Every stop, move or update of the VPN checks what plays right before it acts (no
   answer from the proxy part counts as playing, video still flowing counts as playing). That includes
   restarting a dead tunnel: gluetun is told not to do it by itself (`HEALTH_RESTART_VPN=off`; left on,
   one failed check of its own cut every stream on a tunnel that worked). Coaxial does it (`vpnmend.go`),
   only once gluetun's health check has failed for 90 s and no video has reached a player for 30 s (a
   tunnel that has not been up since its program was started: 30 s, and no look at video, since the proxy
   part runs only once the VPN is up). The hand-off needs gluetun v3.41.0 or newer: an older pinned
   `gluetun_version` ignores `HEALTH_RESTART_VPN` and still restarts by itself. A `HEALTH_RESTART_VPN`
   given in the container's own environment (compose) is replaced; `vpn.extra` is where to set it.
   gluetun's own traffic is kept small the same way (`gluetunEnv`): no version look-up
   (`VERSION_INFORMATION=off`), one ping address, a health check that only connects to `1.1.1.1:53` (no name
   look-up, no TLS), no proxy servers or port forwarding. gluetun stays on `latest` unless `gluetun_version`
   names a tag: a VPN program must take security fixes as they come (taken only when nothing plays).
2. **Never hold or delay video in the proxy.** No reserve, no smoothing, no pacing of the opener, no
   steady delivery for recorders, no held tail packet. Anything held is lost when a recorder hangs up on
   the minute, and every reshaping of the provider's bursts tried so far made players worse.
3. **Measure a stream fix as seconds of video in hand at the player, never bytes.** Bytes reaching the
   player in the same second they arrive from the provider do not clear the proxy. Compute, per reader,
   video duration (PCR/PTS) delivered ahead of wall clock at the moment the next lump arrives after a
   provider pause. On the player-lead bench's recorded feed (`live_lead_test.go`, `COAXIAL_REPLAY_TS`) a
   healthy build's fewest seconds in hand are 5.8 s for the first player and 7.8 s for the joiner, with 0
   stalls through a drop; the broken build fell to 0.3 s. (Earlier write-ups said 9 to 11 s, measured on
   another feed at another moment: compare a change with the bench's own numbers before and after.)
4. **Never rewrite proven live-path code to fix a rare glitch found only by synthetic tests.** The live
   path in `main.go` forwards what it reads and nothing more (incident 24). Any change to it must first
   match or beat the build before it on the player-lead bench (`live_lead_test.go`, first opener and
   joiner). A change that loses lead is a regression no matter how many frame-exact bugs it fixes.
5. **Test on real recorded feeds.** Replay a recorded feed at its recorded read timing
   (`COAXIAL_REPLAY_TS`). Fakes must act like real providers: an opening burst,
   6 to 12 s lumps, reads ending mid-packet, drops, one session per channel, kick-oldest at the cap,
   302 redirects. A fake written to behave the way the fix assumes proves nothing.
6. **6 to 12 s provider lumps are normal.** Every provider seen sends live MPEG-TS as an opening burst,
   then lumps 6 to 12 s apart. Never report the lumps as a finding or as the cause of a freeze.
7. **When the owner says a regression is in our code, it is.** Start from that premise and list
   everything new that runs on the playback path, stream code and background features alike. Do not
   answer with "the bytes are on time", "the provider paused" or a player theory. Only the owner's own
   A/B (credentials straight in the player, no Coaxial) moves a symptom outside Coaxial. If it works
   direct and fails through Coaxial, Coaxial fixes it, even when it passed the bytes unchanged.
8. **"It was fine before build X" means any build since the last smooth one.** Diff from the build the
   owner last watched smoothly, not only from the newest commit.
9. **Always forward.** Never redeploy or rebuild an old commit to bisect. To undo a bad change, restore
   the whole affected file from the trusted build inside a new commit and add back only the glue that
   newer code needs. Piecemeal hunk restores missed the cause twice.
10. **No restart while anything plays or records** unless the owner says so for that moment (it can
    leave a corrupt spot that freezes a recording for good). Pull logs first: a recreate wipes them.
11. **A test that fails correct design behavior is a bad test.** Delete it; do not change the code to
    satisfy it. Every new live-path test must pass on the game-day build first.
12. **Coaxial must never be worse than no proxy.** If common open-source players cope with something a
    provider sends (unflagged keyframes), Coaxial must cope too, without changing the stream (rule 19).
13. **Clean up only what you made** (never `docker image prune` on a shared host) and stop your own
    pollers before playback. Public text names no provider, host, device or person; the pre-push scan
    must block the push, not just print.
14. **Every wait on a path a player uses is a freeze waiting to happen.** A provider connection can go
    quiet without closing; Coaxial exists to run through a VPN tunnel, where this happens. A player
    that reconnects lands back on the same shared channel, so Coaxial may never sit on a dead
    connection longer than it must. On live MPEG-TS that means closing it: `liveQuiet` 25 s between
    reads. Not 20 s: healthy providers pause 15 to 17 s between lumps, and a channel that loops files is
    silent for up to 20 s at each change of file; closed at 20 s, a recorder that does not reconnect
    lost its recording and players replayed earlier video. The known cost: with a recorder on the
    channel, a viewer whose player gives up at 20 s is put back on the quiet stream until 25 s. After
    `liveQuiet` the channel is closed
    for its devices and each player reconnects by itself (rule 19; Coaxial does not ask again in a
    player's place). On HLS, where the relay fetches on a player's request, a playlist or piece that
    sends nothing for 8 s (`pieceWait`) is asked for again at once on a new connection and a half-sent
    piece is carried on with a Range. When one path gets a timeout fix, check the same rule on every
    other path (live MPEG-TS, HLS playlists, HLS pieces, the HLS-to-TS bridge) in the same change. Watch
    for these log lines; each one is a connection that went quiet: `asked again on a new connection`,
    `stopped part way`, `a channel sent nothing for too long and was closed`.
15. **Do not stop until the owner's freeze is found in our code.** When he reports freezes, the answer
    is never "the provider paused" or "it can't be reproduced". List every wait, retry and timeout on
    the path his device uses, read each one, and test each with a fake that goes quiet (not one that
    closes or keeps sending). A log filtered for noise is not evidence that a device was absent: count
    its lines unfiltered first.
16. **Every rule is tested both ways, on a provider that acts like a real one.** A test that a rule acts
    when it should is half a test: the other half is that it stays quiet through healthy real use. Real
    providers state a target duration their playlists do not keep (stated 4 s, moving every 6.2 to
    6.7 s; stated 11 s, moving every 11 to 13.3 s), send pieces slowly at times, stand still 10 to
    16 s on busy channels, refuse reopens, and go quiet without closing. The `*_realistic_test.go`
    stand-ins do this; use them, replay real paces logged on a live system where you can, and prove a
    new test bites by breaking the rule it guards in a scratch copy. The real-feed replays skip in
    CI: run them by hand (`COAXIAL_REPLAY_TS`) after any change to the live path. Fix every known bug before shipping, not after.
17. **A freeze is made to happen on a screen before any code is changed for it.** Reading logs and code
    for a rare freeze produced one wrong fix after another. Force the condition on a stand-in provider
    with the real player engine, in a window someone can watch, on the code as it is; only a change
    that turns that same run from frozen to playing is a fix, and its test must fail with the change
    switched off. Then check on the real device: a bench player and the app on a device can take
    different paths (reload pace, format, recovery), and a run on the wrong path proves nothing. Read
    from the log which format the device really asked for before trusting what it showed.
18. **One change per push to the live path, on top of what works.** When a fix is known, lay only that
    on the code that is running; do not take the chance to remove or rewrite what stands next to it. A
    bench must leave the relay's own reads their own address, as a real system does: one that stamps
    every request with the player's address applies player rules to the relay itself.
19. **Pass the stream on.** Coaxial hands a player what the provider sent, when it arrives. It may change a
    stream only for these: sharing one provider connection or session between devices on a channel, turning
    a provider's HLS into MPEG-TS, pointing addresses back at Coaxial and hiding the login, and what an
    advanced setting a user switched on asks for. It never rewrites timestamps, never makes an HLS playlist
    of its own, never swaps a session under a player that is only reloading, never delays an answer to steer
    a player, and never asks a provider again for a live MPEG-TS channel in a player's place: when the
    provider ends a channel, or sends nothing for `liveQuiet`, the channel is closed for the devices on it
    and each player reconnects by itself. A player that misbehaves on the provider's own stream is the
    player's to fix; do not add code here for it.

## Incident log

Dates are November 2026. "Commit" is in this repository unless the entry says otherwise.

### 1. Third-party restreaming proxies (Nov 8 to 11)
- **Seen:** live HLS froze and restarted about every 30 s; m3u8 fetches took 10 to 20 s; guides came
  back short or days old; a provider drop showed as a visible hitch.
- **Cause:** the proxies went back to the provider's front address on every HLS index refresh, and that
  address opens a new session (with new piece addresses) every time; newest session wins, so the old one
  died. One of them also queued m3u8 requests single file, sent 200 and then ignored a failed guide
  copy (a truncated guide looked complete), served a cached guide of any age, and spliced reconnects
  with no marker.
- **Found:** reading the proxies' source and fetching one m3u8 three times to compare piece names.
- **Fix:** proxies removed; nginx in front of the VPN that remembers each channel's provider redirect,
  so every reader stays on one session (later the relay's `/hl`, `c8f3326`).
- **Lesson:** one provider session per channel; an error after a 200 must abort the response.

### 2. A recorder and a viewer on one channel ended each other (Nov 11 to 14)
- **Seen:** a freeze about every 25 s, 10 s fragments in recordings, channels restarting in a loop.
- **Cause:** the provider allows one session per channel per account and counts an MPEG-TS request and an
  HLS request as two. The recorder pulled TS while players pulled HLS; a format mismatch between the
  channel-list manager and the players did the same.
- **Found:** request extensions per device in the logs; direct tests at the provider.
- **Fix:** the relay (`d61f19c`): one provider connection per channel shared by every reader, HLS-to-TS
  bridge. A first attempt inside nginx's script module leaked memory or damaged the stream and was
  dropped; the small Python relay was the first design that worked. Later HLS is cut from the shared TS
  (`34e4f89`).
- **Lesson:** mixed formats on one channel must never break playback; never answer "use one format".

### 3. Two days of stutter behind nginx (Nov 12 to 13)
- **Seen:** brief stutters on live HLS that came and went, on a player with a thin buffer.
- **Cause:** a new encrypted provider connection for every m3u8 and piece, spread over 20 nginx
  workers (the image default), each with its own pool. **Found:** the owner spotted the worker count.
- **Fix:** `dccf4ca` (one worker, kept-open connections to learned video servers; 99.5% reuse).
- **Lesson:** read the defaults nobody chose. Averages looked fine; the fault was the occasional 1 s.

### 4. A config reload dropped the player (Nov 13)
- **Seen:** a channel cut whenever a new video server was learned. **Cause:** learning one reloaded
  nginx, which retires the worker holding the player. **Fix:** batched reloads and a saved list
  (`dccf4ca`), gone with Caddy (`c8f3326`). **Lesson:** a reload mid-play is a stream drop.

### 5. Hours of buffering blamed on the feed were the VPN route (Nov 13 to 18)
- **Seen:** every device buffered for hours; agents blamed the provider's lumpy feed.
- **Cause:** a VPN host-name pin also matched a multi-hop route entering in another country (123 to
  238 ms, 10% loss) while the exit still showed the right city. One other server froze for unproven
  reasons.
- **Found:** pinging through the tunnel and listing every entry the pin matched.
- **Fix:** pin by server name, exclude multi-hop routes; the picker now filters them (`pick.go`).
- **Lesson:** measure the tunnel before blaming the provider. MPEG-TS has almost no player buffer, so a
  long route shows on TS and hides on HLS.

### 6. Agents' own tests disturbed live playback (Nov 12 to 18, and later)
- **Seen:** HLS stalls, channel restarts and spinners that lined up with agent activity.
- **Cause:** speed tests, downloads and side tunnels through the live tunnel; reads made straight at the
  provider, which ended the owner's session on that channel; heavy test runs on the same host and line.
- **Lesson:** while anything plays, read logs only. Read through Coaxial (it shares the session),
  never straight at the provider. Name your own runs first when a freeze is reported.

### 7. Recordings from an HLS provider grew in jumps (Nov 15)
- **Seen:** a spinner when tuning a channel being recorded. **Cause:** the HLS-to-TS bridge re-read the
  m3u8 a whole target duration late and handed pieces on in bunches. **Fix:** `231148e`.

### 8. Freeze-and-catch-up after a second device joined (Nov 15, Nov 21, Nov 22)
- **Seen:** a joiner showed a picture, raced ahead, then stopped at the next provider pause; later a
  player that hung up and re-asked during its tune got a thin start and spun at a 16 s pause; a reader in
  a channel's first seconds got one lump and then nothing.
- **Fix:** `28e3eaf` (joiner cushion), `5ea6d6d` (low-rate joins got nothing), `bf6abd8` (a re-ask with
  nobody else on the channel gets the full start), `a03cfef` (early joiner).
- **Lesson:** joiner and opener are different paths; read the `started`/`joined` log lines first.

### 9. Holding video in the proxy, tried four times, rejected every time (Nov 14 to 22)
- **Seen:** a per-provider buffer setting (Nov 14) was removed the same night. "Steady delivery" to
  recorders (`1151d4d`) cut the last seconds off recordings and was reverted (`bcf9295`). An adaptive
  reserve emptied at each whole minute (Nov 22) left the feed bare once a minute and froze. Pacing the
  opener (Nov 21) gave spinners and then fast-forward playback.
- **Real cause of the recording spinners they chased:** a bug in the DVR server's playback of a
  recording still in progress. The owner updated it and the spinners stopped, Coaxial's feed unchanged.
- **Lesson:** rule 2. Update the client before redesigning the proxy around its buffering.

### 10. Provider drop rewound the clock (Nov 21)
- **Seen:** a 20 s freeze; a recording jumped back 11.7 s. **Cause:** a re-asked provider starts with
  its opening burst from before the drop. **Fix:** `968c7ba` (`spliceAt`, next keyframe past the clock).

### 11. A restart during a recording froze it for good (Nov 21 to 22)
- **Seen:** the TV froze on one frame playing back a recording. **Cause:** the relay compiled for 15 s
  at start; the recorder got 502s and wrote a half packet and a 26 s clock jump into the file.
- **Fix:** prebuilt image that starts in under a second (`fba2184`); gluetun updates and VPN server
  moves wait until nothing plays (`gluetunfetch.go`, `pick.go`); rule 10.

### 12. Tune freeze on one player after the move to Caddy (Nov 20 to 21)
- **Seen:** a channel opened, froze about 1 s, lost the live marker, then played.
- **Cause:** not the proxy. The owner's own A/B reproduced it playing straight from the provider and on
  a line with none of this stack; multi-audio channels triggered a track switch in that player.
- **What went wrong:** a night of server-side reshaping deployed under a watching viewer. **Lesson:**
  the owner's direct A/B settles "proxy or player"; ask for it early and build nothing until it is in.

### 13. Catch-up of a live channel cut both every minute or two (Nov 22)
- **Seen:** a recording lost video at each cut; catch-up froze and jumped back.
- **Cause:** one provider counts catch-up of a channel as that channel; each side's re-ask ended the
  other. Another provider allowed both.
- **Fix:** `5e82b89`, `cce585a`, then the per-provider "one connection per channel" option (`67c78f5`).
- **Lesson:** provider rules differ; test on more than one before calling a rule standard.

### 14. The hardening rewrite froze every channel (Nov 22, 5 PM, to Nov 23, 4 AM)
- **Seen:** random buffering and freezes, worst in the first minute after a tune, on every channel.
  The game-day build before it had played smoothly all day.
- **Cause:** eight rounds of adversarial review rewrote the live path (`45a5043`, `cb2ab54`): a new
  provider reader, exact resume (`resumeAt`), PID renumbering, the joiner cushion in 64 KB pieces, and
  `whole()`, which held the last packet of every lump until the next lump. After a 12 s provider pause
  players kept 0.3 to 6.5 s in hand instead of 9 to 11 s. The exact guilty line was never named.
- **How it went:** agents argued for hours from per-second byte counts that delivery was real time, and
  called the held packet an accepted limit. Frame-exact tests all passed on the broken path. Two
  partial restores (`e31bef2`, `4bc41a1`) did not stop the freezes.
- **Found:** the owner insisted it was the build; another agent measured seconds in hand per reader.
- **Fix:** `dbe0f33` restored the whole game-day `main.go` with glue only; `78fa67b` put back the one
  glue line it lost (a stale admission hold caused false "limit reached" refusals). The review-era
  helpers and their tests were deleted (`ce34980`) and the player-lead test added.
- **Lesson:** rules 3, 4, 9 and 11. This is the incident the rules were written for.

### 15. A provider drop right after a channel change ended a recording (found Nov 23)
- **Cause:** "do not re-ask a dropped channel within 15 s of another tune" was meant for one-connection
  accounts but applied to all. **Found:** an overnight agent modeled the real sequence (a DVR records,
  the TV changes channel). **Fix:** `726c9ba`. **Lesson:** model real use, not abstract edge cases.

### 16. 24/7 channels looped at every episode change (Nov 23 to 24)
- **Seen:** at each new episode the player replayed video it already had, in a loop. Agents first said
  Coaxial passed the provider's bytes unchanged; it failed through Coaxial, so Coaxial owned the fix.
- **Cause:** the provider plays one file per episode and restarts PCR/PTS/DTS near zero mid-connection.
  It sets the discontinuity flag, but FFmpeg, VLC and Media3 ignore that flag, and FFmpeg reads the
  drop as a 33-bit wrap.
- **Fix:** `c0bec5c` (set the flag) was a dead end. `918fad9` (`clockFix`) adds one offset to every
  timestamp after a jump so the clock carries on; streams that never jump pass byte-identical.
- **Lesson:** check that real players use a mechanism before relying on it. Prove a stream fix on the
  captured failing bytes, in uneven read sizes, and prove a normal capture comes out unchanged.

### 17. After a clock restart, a reconnect rewound or stalled (Nov 24)
- **Cause:** `spliceAt` compared the last clock sent (with the offset) to the re-asked stream's raw
  clock, so the join landed in the wrong place: video repeated about 8 to 11 s, or readers stalled.
- **Found:** an overnight review, on the real functions. **Fix:** `4ecccfe` (compare raw clocks).
- **Lesson:** any state that rewrites timestamps must be undone wherever old and new clocks meet. Grep
  every reader of a rewritten value before shipping.

### 18. VPN checks during playback gave spinners every few minutes (Nov 23 to 24)
- **Seen:** spinners about once per stream on regular channels, right after a build.
- **Cause:** an in-tunnel speed check while playing (`4617174`), then pings to every VPN server every
  5 minutes and to the one in use every minute, during playback (`3357919`). **Found:** the owner said
  the new code did it; agents first answered that the pings were tiny and left outside the tunnel.
- **Fix:** no pinging while anything plays (`33e7a0d`), then hourly and idle only (`09b7165`). Spinners
  stopped at once. A 3.5 hour A/B later could not reproduce the mechanism; the owner's result stands.

### 19. A packet cut short broke the clock fix; a provider restart ended the channel (Nov 24)
- **Cause:** `clockFix` walked a fixed 188-byte grid from the start, so one short packet from the
  provider made it miss every later restart (and risked rewriting payload bytes). Separately, a drop
  followed by 404s while the provider restarted the channel ended it for every reader.
- **Found:** an idle-time survey that recorded real channels through Coaxial and scanned them.
- **Fix:** `8426df7` (track the real packet start and resync; re-ask with backoff for about 60 s while
  readers remain, through the same gates as the first re-ask). Proven by sweeping every read size on the
  real clips, new build against old.

### 20. Background account reads froze a news channel (Nov 24 evening)
- **Seen:** a news channel froze a few minutes after tuning, on the first evening of a new build.
- **Cause:** `e952bdd` logged in to each provider at start, every 30 s while any read failed, then
  every 10 minutes, to learn the connection limit: the only new code making requests during playback.
  The mechanism was never captured (a recreate wiped the evidence).
- **Fix:** removed (`2eed69a`); the limit is a number the user types (`d944ee6`). No freezes since. An
  earlier watch loop logged in to every provider every 20 s (removed in `45a5043`).
- **Lesson:** rule 1. Anything the user knows, the user types in; Coaxial does not poll for it.

### 21. Random freezes for weeks: quiet connections held players up to a minute (Nov 25)
- **Seen:** random freezes on live TV through Coaxial since its first build, on HLS and on MPEG-TS,
  that came back on their own. One was logged as "sent nothing for 18 s" on a news channel.
- **Cause:** every live path waited far longer than any player on a connection that had gone quiet
  without closing: live MPEG-TS 60 s (`quietWait`) before asking for the channel again; an HLS piece
  through the pass-through 60 s; an HLS playlist reload 25 s plus 10 s to connect, after which the
  channel was opened again at the provider, which one provider refuses (403) for minutes. A player
  asking direct would have reconnected after its own 8 to 20 s.
- **How it went:** `c316ea1` and `2a20913` gave the HLS-to-TS bridge an 8 s limit, but nobody checked the
  same rule on the paths players use, so the freezes went on. The agent then retracted the fix. Two
  agents blamed the provider. One read a log filtered for noise, concluded the TV was not on Coaxial at
  all, and built a theory on that. Every fake provider in the tests either sent data or closed; none
  went quiet, so nothing caught it. The owner said throughout that it was our code. He was right.
- **Fix:** `liveQuiet` for live MPEG-TS (25 s: 20 s cut the silence of up to 20 s a looped channel
  makes at a change of file, see rule 14), with a quiet connection asked again however long it ran;
  `livePlaylist` and `resumeBody`: 8 s (`pieceWait`), then a new connection, a Range for a half-sent
  piece, and no re-open of the channel for a quiet reload. Tests: `quiet_connection_test.go` (four
  fail on the old code; a normal 17 s provider pause is still left alone).
- **Lesson:** rules 14 and 15.

### 22. A live HLS player froze for good on a stuck provider session (Nov 26)
- **Seen:** twice in one day, a player alone on a live HLS channel froze on one picture and stayed
  frozen on every channel until its app was closed. Nothing failed in the log.
- **Cause:** the provider's session for the channel stopped moving (12.5 s on 5 s pieces, about 11 s
  on 9 s pieces) while a new session moved at once. Coaxial pins every viewer to one session, so it
  kept handing the player the stopped playlist; the player's own recovery hung. Straight at the
  provider, a fresh tune gets a fresh session.
- **How it went:** the first fix only renewed when the player asked for the channel's own address
  again, and at 15 s; the second only when it re-tuned. The player that froze only reloaded. The next
  fix renewed on reloads after 1.5 target durations, and on a live evening it opened new sessions
  20 times in half an hour on a channel whose playlist moves slower than its stated target (each
  found the provider no further on). Independent reviews then found the re-tune path never learned
  the pace, a refused re-tune was retried at every refresh, and the long-piece ceiling was too high.
  The tests had passed every time because every stand-in moved exactly on its stated target.
- **Fix:** `6ed5382`, `dcb640b`, `b352eb3`, `da64dc8`, `22546f0`, `a05f853`: a lone device's session is
  renewed on a reload or a re-tune once its playlist has stood still past `loneLimit` (1.5 target
  durations, at most `stallCap` 10 s, never under one target); a renewal that finds the provider at
  most one piece on teaches the channel its pace (`learned`, kept per channel in `paces`) and holds
  until the playlist moves; refused renewals wait `renewGap`. Stall lengths are logged exactly
  (`logMove`). Tests: `hls_real_cadence_test.go` (real paces replayed), `hls_*realistic_test.go`.
- **Also found by the same reviews and fixed:** a channel's first MPEG-TS connection that went quiet
  was never asked again (504 after 20 to 30 s; `06e4a5f`, `firstWait`); a proxy part that did not
  answer read as "nothing plays" before a VPN server move or update (`52437ae`); a film with no video
  content type did not count as playing (`52437ae`); a failing VPN health check restarted a tunnel
  video still used (`0b5a82a`: judged by video through the tunnel, as VPN clients judge theirs by
  traffic).
- **Lesson:** rule 16. A fix tested only against fakes that behave the way the fix assumes passed
  six times and misfired on the first real evening.

### Not in Coaxial (so no one re-chases them)
- A network switch near one TV slowed down every few days (300 ms pings); a scheduled power cycle fixed
  it. Ping the player first when everything is slow. Also incidents 9 and 12 (client side), late-night
  slow provider servers and catch-up files with clock jumps, both identical with bare credentials.

### 23. A live HLS player froze for good in an ordinary pause (Nov 28)
- **Seen:** three times in weeks, at random, always on live HLS and never on MPEG-TS: the picture stopped and
  the app stayed frozen until it was closed. Nothing failed in the log: every request was answered, at once.
- **Cause, as far as it was proven:** not a wrong answer from Coaxial. A live playlist moves in lumps and can
  stand still 12 to 15 s on 4 s pieces. One player engine counts reloads that bring nothing new, asked half a
  piece length apart, and gives the stream up at the seventh (about 12.5 s), then opens the channel again. Where
  the stream changed inside that reopen (the sound going from 5.1 to stereo at a break) it takes the reopened
  stream for another one, stops and hands the session to its app. The log of the freeze showed exactly that
  request pattern: seven unchanged reloads in 12.6 s, a new tune, two pieces, silence.
- **How it was found:** by forcing it. A stand-in provider (lumps on a 6.2 s tick, one forced 14 to 15 s
  standstill right after the audio changed) froze that engine on demand, through Coaxial, through the old
  Python stack and straight at the stand-in alike. The margin is one reload: six plays on, seven freezes, so the
  same run survives or freezes with its start shifted by a second.
- **What was done:** `fc09060`: a reload that would hand a device the live playlist it already has waits
  `unchangedWait` (1 s), asks the provider once more and passes that answer on. The count then takes about 19 s
  to run out. Per device; a playlist with something new is answered at once; the relay's own reader is never
  made to wait; no video is held. Tests: `hls_unchanged_reload_test.go`; with the wait switched off,
  `TestCountingPlayerRidesOutAnOrdinaryPause` fails in its 14 s and 15.4 s cases.
- **What is not known:** whether this is what froze the device that was watched. On that device, after an
  update of its app the same day, the forced standstill no longer froze it on the old code: it reloaded every
  4 s, not every 2 s, and never gave up. The wait is a shield for players that count, not a repair of Coaxial.
- **Went wrong on the way:** a first push (`ab6d1d5`) also took out the session renewal of incident 22 and
  rewrote its tests; its build failed and it was undone in full. A bench that stamped every request with the
  player's address applied the wait to the relay's own reader and made the HLS-to-MPEG-TS conversion look
  broken. A test channel handed to a real app was played as MPEG-TS, because the app chose the format.
- **Lesson:** rules 17 and 18.

### 24. Code that changed the stream is taken out

- **What was decided:** after incidents 16 to 23 each added something that altered a stream or its timing to
  cover for a player or a provider, the owner ruled that Coaxial passes the stream on (rule 19).
- **What was removed:** the timestamp rewriting and the replay hold (`clockFix`, `replay.go`; incidents 16, 17
  and the packet resync of 19), the session renewal behind a reloading player with its learned pace (incidents
  20 to 22), `unchangedWait` (incident 23), HLS built from a provider's MPEG-TS (`tshls.go`), and the joiner
  pacing left unreachable since `b5ef606`. Then the reconnect on live MPEG-TS: asking a provider again when a
  watched channel ended or went quiet, the retries through 404 and 503, the second and third ask of a first
  connection, the rules for one-connection accounts that went with them, and the join at a keyframe
  (`spliceAt`). It dated from the first relay ("so that every player does not have to notice and ask by
  itself") and each later piece mended a side effect of the one before; the timestamp rewriting covered for
  the clock step it put inside one connection. About 2,100 program lines in all.
- **What stays:** connection sharing, the new session on a re-tune of an HLS session that stood still 15 s,
  asking a quiet HLS playlist or piece again, HLS to MPEG-TS, and the advanced settings.
- **What to expect:** when a provider ends a live MPEG-TS channel the players on it are disconnected and
  reconnect, as with no proxy; a recorder may end its recording there. Where a provider's clock starts over, a
  player gets that as sent. On a `ts` provider a player asking for HLS is a provider connection of its own.
- **Lesson:** rule 19. The entries above describe code that is gone; read them as history.

### 25. A gluetun update died at its start, and a rebuilt image would not have started the VPN (Nov 29)

- **Seen:** an update to a newer gluetun, installed by itself while nothing played, never connected: the VPN was
  down 2 minutes, then the update was undone and that build left alone (`skip.json`).
- **Cause:** the image was built on gluetun's own image and downloaded only gluetun's program into it. gluetun
  runs `openvpn<version> --version` at every start, WireGuard included, and the newer build named `openvpn2.7`,
  which only its own newer image has (it dropped 2.6). The quick check of a download (`format-servers -help`) does
  not touch OpenVPN. Worse was waiting: any rebuild of this image would take in gluetun's newer base (2.7, no 2.6)
  while the copy kept from before named 2.6, the newest build was left alone, and the start loop tried that copy
  every 30 s for good. The VPN would never have come up.
- **What was done:** the image holds no gluetun at all (the owner's intent: never redistribute it, download the
  newest at run time and keep it). It is plain Alpine with the system packages gluetun's image installs. At the
  first start the program is downloaded, with the page saying so until it is in. What the program expects of its
  image is read from that image's own description at download and kept with the copy: its environment (gluetun's
  defaults) and its OpenVPN names, each linked to the closest OpenVPN installed here (`openvpnLinks`). A copy whose
  OpenVPN does not run is refused before the VPN is stopped for it (`runsHere`), and an update that cannot be had
  leaves the running VPN alone. Copies are kept in `gluetun/programs`; the old `gluetun/bin` is removed.
- **Lesson:** a downloaded program depends on more than its own file. Read what it needs from the same source it
  came from, at the same time, and check it before stopping anything that works.

## The VPN server picker

How the picker decides, so that nobody "improves" it back into hopping. The code and the full note are in
`record.go`; the pinging is `probe.go`, the buttons and the choice per set of settings `pick.go`.

- **It must not thrash.** The owner's rule: "every time it refreshes, oh this one looks good, oh that one looks
  good" must be impossible. A move is a VPN restart. Any change to the rule is run against `record_test.go`
  first: 257 alike servers over 200 checks move zero times after the first choice; a server better at every other
  check, or two trading first place, move nothing; a clearly better one moves the VPN once.
- **Everything checked is kept**, in `gluetun/servers-<service>.json`: every server's last check, smoothed values,
  score and rank, the choice per set of settings (`pickKey`) with its moves, and the last checks with their
  decision. A check is compared with that record, never judged alone. A missing or damaged file is a clean start;
  a newer build's file is moved aside (`.v<version>`); servers not checked for 30 days leave the file.
- **The score:** `100 x floor(smoothed loss % / 2) + smoothed median ms + 0.25 x smoothed jitter ms`, lower is
  better; a new check counts 30%.
- **The rule:** move when the server in use is bad (5% and 3 pings lost, two checks running), or when another has
  been ahead by more than the margin (the largest of 2 ms, a tenth of the median in use, 3 times the two servers'
  own noise as it was before this check, each check's step capped so a lasting step is not noise) in 3 of the last
  4 counted checks and the one in use has had a day. A check asked from the page counts only about 3 hours after
  the last counted one. When a quarter or more of the servers (3 at least) lose pings in one check, the loss is the
  user's line: nobody is ahead on loss in it and the one in use is not counted lossy. A chosen server missing from
  one check's list stays (two running: move). A failed move clears the target's marks. Otherwise stay. Never a fixed number
  of milliseconds alone: in a city where everything answers in 5 ms, "15 ms closer" never happened and the picker
  was blind.
- **Rule 1 holds here unchanged:** rounds every 3 hours, only after the quiet spell, the first one after a start
  included; a round stops when something plays; what plays is looked at again right before a move. The record adds
  no traffic: it is a file, and the sums of what was carried come from the proxy part over the inside socket.
- **A choice is not deleted because the settings name a server for a while.** It is kept under its settings and
  used again when they come back; `dropChoice` unchooses only a choice for the settings in use.
- **What a stream saw is recorded, and decides nothing.** One server's waits do not show whose fault they were.
- **One log line per check**, at the normal level: `VPN server check: 255 of 257 servers answered in 24 s; <name>
  ranks 4 of 255 (...); stays: ...`. When the owner asks whether the checks ran, that line and the file's `rounds`
  are the answer.

## Common threads of buffering

1. **Background traffic during playback.** Account logins every 20 s, then every 10 minutes; a speed
   check; ping sweeps every minute; agents' own tests. Each was small, each was defended as harmless,
   and each lined up with freezes that stopped when it stopped. While something plays, add none.
2. **Reshaping or holding the provider's bytes.** Buffer settings, steady delivery, reserves, opener
   pacing, joiner cushions handed out wrong, a held tail packet, the rewritten reader. The provider's
   burst-and-lump shape is what players are built for; every attempt to improve it in the proxy cost
   players their lead or cost recorders their last seconds.
3. **Measuring the wrong thing.** Bytes acked, frame counts, CC errors and "delivery in the same second"
   all looked perfect on builds that froze. Seconds of video in hand per reader was the number that
   separated good builds from bad, and only on a real recorded feed.
4. **Synthetic review loops rewriting proven code.** Reviewers find what their fakes act out. Fakes that
   behaved the way the fix assumed passed the fix, and the fixed code froze in real use.
5. **Reconnect and clock edges.** Opening bursts that rewind the clock, providers restarting clocks per
   file, short packets, 404s during a channel restart, and an offset compared with a raw clock. Each
   was found on real feeds, fixed on captured bytes, and left normal streams byte-identical.
6. **Arguing instead of hunting.** In most incidents the first agent answer was "the provider pauses",
   "the player jumps to live" or "the bytes are on time". The owner was right every time it was our
   code; the two times it was not, his own A/B or a client update showed it. Start from the report,
   list what changed on the playback path, and remove the biggest suspect.
7. **Restarts under a viewer.** Deploy-observe-redeploy nights, reloads and surprise recreates made
   many of the freezes being chased. One tested deploy, only when nothing plays.
8. **Waits longer than a player's.** A quiet connection costs the player whatever Coaxial waits. Fix a
   timeout on every path at once, and test with a fake that goes quiet.
9. **Fakes that keep the rules the code assumes.** Playlists that move exactly on their stated target,
   pieces that arrive at once, a provider that never refuses. Every rescue and timer passed against
   them and misfired on real ones. Test both ways on realistic stand-ins (rule 16).
