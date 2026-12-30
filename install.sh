#!/bin/sh
# Copies muster onto this Mac, connects Claude Code, and starts it at login.
set -eu
cd "$(dirname "$0")"
[ "$(uname -s)" = Darwin ] || { echo "This installer is for a Mac."; exit 1; }
case "$(uname -m)" in arm64) a=arm64 ;; *) a=amd64 ;; esac
[ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" = 1 ] && a=arm64
dir="$HOME/.local/bin"
for d in /opt/homebrew/bin /usr/local/bin; do
  case ":$PATH:" in *":$d:"*) [ -w "$d" ] && dir=$d && break ;; esac
done
mkdir -p "$dir"
cp "muster-darwin-$a" "$dir/.muster-new"
chmod 755 "$dir/.muster-new"
# macOS blocks downloaded programs that aren't signed by a registered developer.
xattr -d com.apple.quarantine "$dir/.muster-new" 2>/dev/null || true
mv -f "$dir/.muster-new" "$dir/muster"
"$dir/muster" install
case ":$PATH:" in
  *":$dir:"*) ;;
  *) echo; echo "One more step, so your terminal can find it:"; echo "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.zshrc && source ~/.zshrc" ;;
esac
