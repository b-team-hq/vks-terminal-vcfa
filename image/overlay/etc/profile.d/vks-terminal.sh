# VKS toolbox: what an interactive login shell shows first, and the clear it offers.
case $- in *i*) ;; *) return 0 ;; esac
/usr/local/bin/toolbox-info --brief
# When the toolbox ends by itself (toolbox-start wrote the hours, if it ends at all).
if read -r idle busy 2>/dev/null < /var/lib/vks-terminal/idle; then
  case $idle in 0) ;; *) echo "This toolbox ends after $idle hours with no terminal open and nothing running, and your files go with it." ;; esac
  case $busy in 0) ;; *) echo "If something still runs, it ends $busy hours after you were last connected." ;; esac
fi
unset idle busy
# The image has no ncurses tools; this does what `clear` would.
clear() { printf '\033[H\033[2J\033[3J'; }
