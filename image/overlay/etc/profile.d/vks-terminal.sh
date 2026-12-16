# VKS toolbox: what an interactive login shell shows first (the cluster, and when the toolbox ends by
# itself, if it does), and the clear it offers.
case $- in *i*) ;; *) return 0 ;; esac
/usr/local/bin/toolbox info --brief
# The image has no ncurses tools; this does what `clear` would.
clear() { printf '\033[H\033[2J\033[3J'; }
