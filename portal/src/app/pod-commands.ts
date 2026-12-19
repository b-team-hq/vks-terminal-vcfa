// The commands the page runs in the toolbox pod over the exec websocket (Vcfa.execUrl). VCF
// Automation's vSphere Namespace proxy decodes the query once more before passing it on: an & in an
// argument splits it, + becomes a space and %XX is decoded. So no argument may hold those
// characters (Vcfa.execUrl refuses one that does).

/** Where in the pod the shells' sockets are, one per user (shellCommand). */
const SHELLS = '/tmp/vks-terminal';

/** A user's name made safe for a file name: it names the user's shell in a toolbox pod. */
export function shellName(user: string): string {
  return (
    user
      .toLowerCase()
      .replace(/[^a-z0-9._-]+/g, '-')
      .replace(/^[.-]+/, '')
      .slice(0, 64) || 'shell'
  );
}

/** The toolbox image's command for the user's shell (in vks-terminal-toolbox's auth/cmd). */
const SHELL = '/usr/local/bin/vks-terminal-shell';

/**
 * What tells whether a toolbox has vks-terminal-shell: it prints "vks-terminal-shell VERSION". A
 * toolbox image from before it has none, and the exec fails.
 */
export const SHELL_CHECK_COMMAND = [SHELL, '--version'];

/** The toolbox image's command for uploads (in vks-terminal-toolbox's auth/cmd). */
const FILES = '/usr/local/bin/vks-terminal-files';

/**
 * What tells whether a toolbox can take uploads: vks-terminal-files prints "vks-terminal-files
 * VERSION". A toolbox image from before it has none, and the exec fails.
 */
export const FILES_CHECK_COMMAND = [FILES, '--version'];

/**
 * The command that writes uploaded files into the user's home folder: `vks-terminal-files put`,
 * which reads where and what from its standard input (uploadExec), never from its arguments.
 */
export const UPLOAD_COMMAND = [FILES, 'put'];

/**
 * The command for the user's shell, ROWS by COLS characters. The shell runs under dtach, one per
 * user (SHELL, from shellName, names it), so it outlives the connection: connecting again returns
 * to it.
 *
 * The command sets the terminal's size itself, because in a vSphere Pod the exec size messages do
 * not work (see ExecSession). Returning to a shell, it ends that shell's earlier clients (which a
 * dropped connection leaves behind) and makes the shell, or a full-screen program, redraw what a
 * fresh terminal would otherwise not show.
 *
 * With HELPER (the toolbox has vks-terminal-shell, SHELL_CHECK_COMMAND), the command is that
 * program, with the shell's name and size as its arguments. Without it, the command is the script
 * that toolboxes from before it need, which does the same with ps, setsid, stty and a guessed half
 * second; without dtach, it is a plain login shell.
 */
export function shellCommand(shell: string, rows: number, cols: number, helper = false): string[] {
  const size = (n: number, min: number) =>
    String(Math.min(1000, Math.max(min, Math.floor(n) || min)));
  if (helper) {
    return [SHELL, shell, size(rows, 2), size(cols, 10)];
  }
  const dtach = 'dtach -A "$s" -E -z -r winch bash -l';
  // The indentation shows the script's nesting, so Prettier leaves it alone.
  // prettier-ignore
  const script = `d=${SHELLS}; ` + 's="$d/$1"; mkdir -p "$d"; ' +
    'if command -v dtach >/dev/null; then ' +
      'if command -v ps >/dev/null; then ps -eo pid=,ppid=,args= | while read -r pid ppid args; do ' +
        'if [ "$ppid" = 0 ]; then if [ "$args" = "dtach -A $s -E -z -r winch bash -l" ]; then kill "$pid"; fi; fi; ' +
      'done; fi; ' +
      'if [ -S "$s" ]; then if command -v setsid >/dev/null; then ' +
        'stty rows "$(($2 - 1))" cols "$3"; ' +
        `setsid -f sh -c 'sleep 0.5; stty rows "$1" cols "$2"' redraw "$2" "$3" >/dev/null 2>/dev/null; ` +
      'else stty rows "$2" cols "$3"; fi; else stty rows "$2" cols "$3"; fi; ' +
      `exec env TERM=xterm-256color ${dtach}; ` +
    'fi; ' +
    'stty rows "$2" cols "$3"; exec env TERM=xterm-256color bash -l';
  return ['sh', '-c', script, 'vks-terminal', shell, size(rows, 2), size(cols, 10)];
}

const AUTH = ['/usr/local/bin/vks-terminal-auth'];

/**
 * The command that takes the user's session token on its standard input: `vks-terminal-auth
 * token` (auth/ in vks-terminal-toolbox; see runExec). The pod keeps ATTACHMENT, the
 * terminal connection it is for, with the token. It comes in the environment, where a toolbox from an
 * earlier version, which knows no attachments, does not mind it.
 */
export function tokenCommand(attachment: string): string[] {
  return ['env', `VKS_TERMINAL_ATTACHMENT=${attachment}`, ...AUTH, 'token'];
}

/**
 * The command that removes what FORGET_COMMAND does once the connection ATTACHMENT to SHELL ended,
 * unless the shell still runs, or another tab has given the pod a token since: `vks-terminal-auth
 * release`, which prints "removed" or "kept". A toolbox from an earlier version does not have it, and refuses.
 */
export function releaseCommand(attachment: string, shell: string): string[] {
  return [
    'env',
    `VKS_TERMINAL_ATTACHMENT=${attachment}`,
    `VKS_TERMINAL_SHELL=${SHELLS}/${shell}`,
    ...AUTH,
    'release',
  ];
}

/**
 * The command that removes the user's session token, and the cluster certificate made from it,
 * from the pod: `vks-terminal-auth forget`.
 */
export const FORGET_COMMAND = [...AUTH, 'forget'];
