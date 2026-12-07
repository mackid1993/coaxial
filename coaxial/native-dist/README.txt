Coaxial for macOS and Linux (experimental)

Coaxial carries your IPTV providers through a VPN, from a machine in your home. This is the program on its own,
without Docker. The Docker image is still the recommended way to run it.

This build connects with WireGuard only, and needs no administrator rights and no VPN app: the VPN runs inside
Coaxial, and only Coaxial's own connections to your providers go through it. Your computer's network is left as
it is.

1. Keep this folder together, where you want Coaxial to live. Everything it keeps stays in it.
2. In a terminal, in this folder:

     ./coaxial setup

   It asks whether you use Coaxial as an IPTV proxy or a SOCKS5 proxy, which ports to use (it suggests them),
   and offers to start Coaxial at boot.
3. Open the web page it prints, and fill in your providers and your VPN there.

Other commands: coaxial help.

coaxial.example.json shows what setup writes (coaxial.json). Files in this folder after setup:
  coaxial.json   your answers to setup
  config/        settings.json and the VPN servers' lists
  coaxial.log    the log (macOS; on Linux: journalctl -u coaxial)
