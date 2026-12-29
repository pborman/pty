# pty

pty keeps shell sessions running on a machine after you disconnect from it,
and lets you get back to them later, from the same terminal or a different one.
It is in the same family as `screen` and `tmux`, but it does much less.  There
are no windows, no panes and no status line.  You get your shell, and when you
come back you get it again, with the screen the way you left it.

I wrote it for my own use, originally for working on Linux machines from my
Mac, and these days on the Mac itself.  It is a personal project and parts of
it show that, but I use it every day.  It runs on Linux and macOS.

## Installing

You need Go 1.21 or later:

    go install github.com/pborman/pty@latest

The binary is both the client and the server, so there is nothing else to
install or start.  The usual way to use it is straight from ssh:

    ssh -t remotehost pty

The `-t` matters; pty needs a terminal.

## Sessions

The first time you run pty there are no sessions, so it asks for a name:

    Name of session to create (or shell) [Session-1]:

Press return to take the suggested name, or type your own.  A name can use
letters, digits, spaces and `_ - . + ! = : [ ] < > { }`.  It cannot start with
a dot and cannot be `log`.  Typing `shell` (or `sh`) just runs your shell
without pty, which is handy when you ssh in for something quick.

pty then starts a server for the session in the background.  The server starts
your shell, as a login shell, on a new pseudo-terminal, and your pty connects
to it.  Your shell is your `$SHELL` unless you pick another (see `shells` under
Configuration).  When you disconnect, the server and the shell keep running.
A session ends when its shell exits.

When there are sessions already, pty lists them and asks which one you want:

    shell) Spawn /bin/ksh
     name) Create a new session named name
        1) build (0 Clients)  (120x40)
             pty 41233 (~/src/pty)
              ⬑ [-ksh] (~/src/pty)
                ⬑ vi [main.go] (~/src/pty)
        2) mail (1 Client) inbox (80x24)
             pty 40112 (~)
              ⬑ [-ksh] (~)
    Please select a session [Session-1]: [1]:

Each session shows how many terminals are attached to it, its title if it has
one, and the size of the terminal that last used it.  Under that is what is
running in it, so you can tell your sessions apart.  Editors show the files
they have open.  Pick a session by number or by name.  A new name creates a
session (pty asks first, unless it is the suggested name).

The numbers in brackets after the prompt are sessions that nobody is attached
to and whose last terminal was the same size as yours.  Press return and you
get the first of them.  If there are none, return creates the suggested new
session.

You can skip the menu:

    pty build          attach to the session named build
    pty -c build       the same, but create it if it does not exist
    pty --new build    create build; it is an error if it already exists

Attaching by name to a session that someone else is attached to asks
`Continue? [y/n]` first.  `-y` answers yes for you.

`--detach` creates a session without connecting to it, for when you want a
session ready for later:

    pty -c --detach build

### Getting back to the right session

If your terminal gives each window or tab an ID, you can pass it with `--id`.
macOS Terminal and iTerm2 set `TERM_SESSION_ID`, so:

    ssh -t remotehost "pty --id $TERM_SESSION_ID"

The double quotes make the ID expand on your Mac, not on the remote machine.
pty remembers the ID of the terminal that last attached to each session.  In
the menu, that session is marked with `+` and becomes the default.  With
`--auto` pty does not show the menu at all.  It attaches to the session with
your ID if nobody else is using it, or else to an unused session whose last
terminal was the same size as yours.  It only shows the menu if neither
exists.

### Listing and cleaning up

    pty --list         the running sessions, with client counts and titles
    pty --mlist        the same as COUNT:NAME lines, for scripts
    pty --dead         sessions whose server is gone (the machine rebooted, say)
    pty --clean        remove the dead sessions

## Inside a session

pty passes everything through to your shell except its escape character,
which is `^P`.

    ^P .     disconnect, leaving the session running
    ^P :     run a pty command
    ^P ^P    send a single ^P to the shell

Use `-e` to pick another escape character, such as `-e '^]'`, `-e x` or
`-e '\035'`.  `-e ''` turns it off entirely.

`^P :` prompts with `Command:`.  The command line is split into words the way
a shell would split it, so quotes work.  The commands are:

    help              list the commands
    title [TEXT]      show the session's title, or set it to TEXT
    list              list the terminals attached to the session and where
                      each is connected from (* is you)
    excl              disconnect every other terminal from the session
    ps                show what is running in the session
    env [NAME...]     show your environment (the client's, not the shell's)
    setenv NAME...    type NAME=value into the shell for each NAME, using
                      your environment's value
    ssh               type SSH_AUTH_SOCK=value into the shell
    tee FILE          copy all further output to FILE; "tee -" stops
    save FILE         write what pty has recorded of the screen to FILE
    escapes alt|normal  list the escape sequences in that recorded screen
    dump              write a goroutine dump to the logs

`setenv` and `ssh` really do type the text, followed by return.  Use them at
a shell prompt.  `tee` and `env` run on your side of the connection, and
`save` runs in the server, so give `save` a full path.

Inside a session the shell has `_PTY_NAME` (the session name), `_PTY_SOCKET`
and `_PTY_SHELL` set.  pty will not create or attach to a session from inside
one of its own, but `--list` and the other listing options still work there.

## Coming back to a session

The server records what the shell writes, up to a megabyte each for the
normal screen and for the alternate screen that full-screen programs like vi
use.  When you attach, pty clears your screen and replays the record, so you
see what you would have seen if you had never left.  If a full-screen program
is running, you get its screen too.

The record is reset when the screen is: clearing the scrollback (`ESC [ 3 J`,
which `clear` sends on most systems) empties the normal screen's record, and
erasing the alternate screen empties its record.  If your terminal can tell
pty that it has cleared itself (iPadSSH does this on Cmd-K), pty starts the
record over from what the terminal says it is showing.  The terminal does this
by sending, as input, `ESC ] 7720 ; clear ; BASE64 ST`, where BASE64 encodes
what is now on its screen, ending with the cursor position.

Some things are not recorded, because replaying them later would do harm:

* Questions programs ask the terminal: device attributes, cursor position,
  modes, colors, the window size and title, the terminal's version, and so
  on.  The terminal answers by typing the answer, so replaying a question
  makes your terminal type an old answer into whatever is running when you
  attach.  If a sequence sets one color and asks about another, only the
  setting is kept.
* Window changes: moving, resizing, iconifying.
* The clipboard (OSC 52).  Replaying it would put old text on your clipboard.

All of this applies only to the record.  Everything is passed straight
through to the terminals that are attached when it happens, except questions
for pty itself (see Asking pty from a program).

If a program dies in the middle of an escape sequence, the record could miss
everything after it.  Typing `^C` ends any sequence pty is still waiting on.

## More than one terminal

Any number of terminals can attach to one session.  They all see the same
output, and whatever any of them types goes to the shell.  The terminal that
typed most recently (or resized its window most recently) is the primary one.
The session's window size follows the primary terminal, so a small window and
a large one will fight over full-screen programs.  `^P : excl` is the cure.

`^P : list` shows the attached terminals, one to a line, with a `*` against
the one you are typing in:

    /dev/ttys003 (10.0.0.9) *
    /dev/ttys007 (local)

The address is where that terminal's ssh login came from.  Each pty reports
it when it attaches: the first field of its `SSH_CONNECTION`, or of
`SSH_CLIENT` if `SSH_CONNECTION` is not set.  `(local)` is a terminal with
neither, which is one on this machine.  A terminal whose pty is too old to
report it is listed with no parentheses.  The address is shown here and
nowhere else; a program that wants it has to ask for the variable (see Other
variables from the terminal).

When a program asks the terminal a question, every attached terminal answers.
pty passes on the answers from the primary terminal only, or from the first
terminal to answer if there is no primary one yet.  An answer does not make a
terminal primary, since nobody typed it.

## Asking pty from a program

A program in a session can ask pty a question by writing this to its
terminal:

    ESC ] 7717 ; pty ; SUBJECT ; NAME TERM ESC [ c

TERM is BEL or ST (`ESC \`).  SUBJECT and NAME are each 1 to 32 lower-case
letters, digits and hyphens.  NAME may be followed by `;` and an argument,
for a question that takes one.  The session's server takes the question out
of the output, so no terminal sees it and it is not recorded, and types the
reply as input to the program:

    ESC ] 7717 ; pty ; SUBJECT ; NAME ; STATUS ; BASE64 TERM

SUBJECT, NAME and TERM are the ones in the question.  BASE64 is the answer
itself, which may be empty.  STATUS is one of:

    ok           BASE64 is the answer
    unknown      this pty does not know that subject or name
    bad          the question is malformed; if it is SUBJECT or NAME that
                 is wrong, both are empty in the reply
    noclient     it is about the terminal, and none is attached
    noprimary    it is about the terminal, and none of them is primary yet
    disabled     that question is turned off in config.yaml
    unset        what was asked for has no value
    denied       the terminal's pty does not give that out
    noanswer     the terminal's pty is too old to be asked, or did not answer

The subject `server` has four questions.  `ayt` ("are you there") is answered
`ok` and nothing more:

    ESC ] 7717 ; pty ; server ; ayt BEL ESC [ c       the question
    ESC ] 7717 ; pty ; server ; ayt ; ok ; BEL        the reply

`version` asks which build of pty the session's server is.  The answer is
what `pty --version` prints, but for the server, which was started when the
session was created and may be much older than the `pty` you have now.  It
includes the path of the server's binary, so it tells that to anything that
can write to your terminal, a machine you ssh to from the session included;
`disable` it in `config.yaml` if you would rather it did not.

`name` asks what the session is called.  The session's shell already has
that in `_PTY_NAME`; this is for a program that does not, such as one on a
machine you ssh to from the session.

`clients` asks how many terminals are attached to the session.  The answer is
the number in decimal, `0` when there are none.  It counts the terminals that
`^P : list` shows, whether or not one of them is primary.

The subject `client` is for questions about the primary terminal, the one
you last typed in.  It has two questions.

`version` asks which build the pty attached to that terminal is.  The answer
is what `pty --version` prints for it, which each pty tells the server when
it attaches.  It is not the answer `pty --version` gives in the session's
shell: that is for whichever `pty` the shell finds, and the one attached to
the terminal may be another binary, started days ago.  A pty too old to tell
the server is answered for with `noanswer`.  Like the server's, the answer
includes the path of the binary.

`env` asks for an environment variable of the pty running in that terminal.
The argument is the variable's name:

    ESC ] 7717 ; pty ; client ; env ; DISPLAY BEL ESC [ c
    ESC ] 7717 ; pty ; client ; env ; ok ; OjA= BEL

(`OjA=` is `:0`.)  The server does not know the answer, so it passes the
question to that terminal's pty and waits up to a second for it.  That pty
gives out only the variables you have listed in `config.yaml` (see `env`
under Configuration), which is none until you list some.  The reply is:

    ok           BASE64 is the value, which may be empty
    unset        the variable is not set there
    denied       the variable is not on the list, whether or not it is set;
                 or its value is longer than 32768 bytes
    noanswer     that pty is older than this question, or it did not answer
                 within the second
    bad          there is no name, or the name has an `=` in it

A variable named in `forward` (see ssh-agent and other sockets) is different.
The server answers for it itself, with the path of pty's own socket, which is
the value the shell should have.

Replies are typed in the order the questions were asked, so a question asked
straight after an `env` waits for it.

Turn off echo and line buffering (raw mode will do) before asking.  The reply
does not end with a newline, so a program reading whole lines never gets it.

The `ESC [ c` at the end is a Primary Device Attributes query, which nearly
every terminal answers.  It is part of the question, must be spelled exactly
that way, and must come directly after TERM.  pty removes a question without
it but does not reply.  With it, a program can tell whether pty is there from
what it reads first:

* The reply above: pty is there.  pty removed the `ESC [ c` too, so no answer
  to that is coming.
* An answer to the `ESC [ c`, which starts with `ESC [ ?`: there is no pty.
  The terminal ignored the question and answered the query.  A pty from
  before these questions existed looks the same.
* Nothing: the terminal answers neither, or no terminal is there to answer,
  so you still need a timeout.

The reply comes from the nearest pty, the first one the program's output
reaches.  If you ssh from a session to another machine and run the program
there outside pty, the pty that answers is the one on the machine you came
from.  If `tmux` or `screen` is between the program and pty, it swallows the
question, and answers the `ESC [ c` itself.

pty answers even when no terminal is attached.  It drops a question longer
than 4096 bytes without replying, and it drops replies once 64 are waiting
for a program that is not reading its input.

Questions can be turned off, one at a time or all together, with `requests`
in `config.yaml` (see Configuration).

### pty --ask

`pty --ask` does all of the above for you, which is what a shell script
wants:

    pty --ask [-q] [-t DURATION] SUBJECT NAME [ARG]

It asks through its terminal (`/dev/tty`), so its output can go to a pipe or
a `$(...)`, and it works wherever a program's question would: in a session,
or on another machine you reached by ssh from one, if pty is installed
there.  The answer, if there is one, is printed on the standard output.  The
exit status says what happened:

    0    pty answered, with the status ok
    1    pty answered with some other status, which is printed
    2    there is no pty: the terminal answered instead
    3    nothing answered in time
    4    it could not ask: no terminal, or bad arguments
    5    pty answered with the status unset, which is printed

So this tells a script whether it is running under pty:

    if pty --ask -q server ayt; then ...

`-q` leaves out the messages for statuses 1, 2, 3 and 5.  `-t` sets how long to
wait for an answer, 2 seconds unless you say otherwise; that only matters for
a terminal that answers nothing, since pty and most terminals answer at once.
Anything you typed while it was waiting is lost.

Unlike the rest of pty, `--ask` is meant to be run in a session's shell.
`pty --ask --help` prints a summary of all this.

## ssh-agent and other sockets

When you come back to a session from a new ssh login, the shell still has the
`SSH_AUTH_SOCK` of the login that started it, which is gone.  There are two
ways around this.

The better one is to let pty forward the socket.  Put this in
`~/.pty/config.yaml`:

    forward:
      - SSH_AUTH_SOCK

Then `SSH_AUTH_SOCK` in the session's shell points at a socket of pty's own,
and pty passes each connection to it on to the primary terminal's ssh-agent.
That is the agent of whichever terminal you are typing in.  This works for any
variable that names a unix domain socket.  It only happens if the login that
created the session had the variable set; pty does not invent one.

The other way is `^P : ssh` at a shell prompt, which types the current
`SSH_AUTH_SOCK=...` into the shell for you.

## Other variables from the terminal

`SSH_CONNECTION`, `SSH_CLIENT`, `DISPLAY` and the other variables that
describe a login go stale the same way: the shell keeps the ones from the
login that created the session.  `pty --ask client env NAME` prints the value
NAME has in the pty of the terminal you are typing in, so a shell function
can bring them up to date.

First say which variables pty may give out, in `~/.pty/config.yaml`:

    requests:
      env:
        - SSH_CONNECTION
        - SSH_CLIENT
        - DISPLAY

Anything that can write to your terminal and read from it can ask for them,
and that includes a program on a machine you ssh to from the session.  List
only what you do not mind such a program learning; `SSH_CONNECTION`, for one,
holds the address you logged in from.

Then put this where your shell reads it at startup.  It works in sh, bash,
zsh, ksh and dash:

    ptyenv() {
        for _v in SSH_CONNECTION SSH_CLIENT DISPLAY; do
            _x=$(pty --ask -q client env "$_v")
            case $? in
            0) export "$_v=$_x" ;;
            5) unset "$_v" ;;
            esac
        done
        unset _v _x
    }

Run `ptyenv` when you come back to the session.  Each variable the terminal
has is set to its value there, and each one it does not have is unset.  A
variable is left as it was if pty will not give it out, if the terminal's pty
is too old to be asked, or if there is no pty at all.

csh and tcsh have no functions, and a `foreach` cannot go in an alias, so the
loop goes in a file of its own, say `~/.ptyenv.csh`:

    foreach v (SSH_CONNECTION SSH_CLIENT DISPLAY)
        set x = "`pty --ask -q client env $v`"
        set s = $status
        if ($s == 0) then
            setenv $v "$x"
        else if ($s == 5) then
            unsetenv $v
        endif
    end
    unset v x s

and `~/.cshrc` gets an alias that reads it:

    alias ptyenv 'source ~/.ptyenv.csh'

A variable you `forward` may be in the function's list too.  pty answers for
it with its own socket, so `ptyenv` does not undo the forwarding, and it need
not be under `env`.

Each variable is a question of its own, and what you type while `ptyenv` is
running may be lost.

## Configuration

pty reads `~/.pty/config.yaml` when it starts.  Besides `forward` above, it
can have a `shells` list, a `sequences` list, a `close_timeout` and a
`requests` entry.

`shells` lists the shells a new session may run, in the order you prefer
them:

    shells:
      - /opt/homebrew/bin/bash
      - /bin/zsh

pty uses the first one it can run.  A name without a slash, such as `fish`,
is looked up in your `PATH`.  If you list none, or none of them can be run,
pty uses your `$SHELL`, and failing that the first of `/usr/bin/ksh`,
`/bin/ksh`, `/bin/sh`, `/usr/bin/bash`, `/bin/bash` and `/bin/zsh` that it
finds.  In the session, `$SHELL` is set to the shell pty chose, so programs
that start a shell start the same one.  The choice is made when the session
is created, so changing the list does not affect sessions that are already
running.  Typing `shell` at the session menu runs the same shell.

`close_timeout` is how long a session waits, when it closes a terminal's
connection, for that terminal to take the output still waiting for it:

    close_timeout: 30s

It is 5 seconds unless you say otherwise.  A terminal that has not caught up
by then (it is stopped with `^S`, or the link to it is dead or very slow) is
disconnected anyway and loses the rest.  Raise it if you attach over slow
links and lose the end of the output when you are detached.  Like `shells`,
it is read when the session is created.

`requests` turns off the questions a program can ask pty (see Asking pty from
a program):

    requests:
      enabled: false
      disable:
        - client
        - server;ayt
      env:
        - SSH_CONNECTION
        - LC_*

Each entry of `disable` is `SUBJECT;NAME`, which turns off that one question,
or `SUBJECT` alone, which turns off every question with that subject,
including any that a later pty adds.  A question that is turned off is still
taken out of the output and still gets a reply, with the status `disabled`,
so the program asking knows pty is there and does not wait.  An entry may
name a question this pty does not have.

`enabled: false` turns the whole thing off, and `disable` then has no effect.
pty no longer looks for questions in the output at all.  One that is asked
goes on to the terminal like anything else and gets no reply from pty, so to
the program there is no pty, or if this session is inside another pty's, that
one answers.  Leaving `enabled` out is the same as `true`.

`enabled` and `disable` are also read when the session is created.

`env` lists the environment variables a pty gives out when a program asks for
one of its terminal (see Other variables from the terminal).  Each entry is a
shell pattern that has to match the whole name: `*` is any run of characters,
`?` is any one character, and `[A-Z]` is one character of a set.  So `LC_*`
matches `LC_ALL`, and `TER` does not match `TERM`.  Capitals matter.  Put
quotes around an entry that starts with `*` or `[`, as in `'*_PROXY'`, or
YAML takes it for something of its own and pty stops with an error.  With no
`env`, pty gives out nothing.

`env` is the one entry that is not fixed when pty starts.  It is used by the
pty attached to the terminal, not by the session's server, and that pty looks
at `config.yaml` each time it is asked for a variable.  If the file is not
the one it last read (the inode, size or modification time differs) it reads
the list again, so a change to `env` takes effect at the next question,
without detaching.  Nothing else in the file is read again.  If the file
cannot be read at that point, or the list has a mistake in it, pty gives out
nothing until it is put right, and says why in its log (see Files).

Each entry in `sequences` names more sequences to keep out of the record,
and optionally the answer the terminal gives to each, which is then passed on
from one terminal only.  You only need this for something pty does not
already know about, usually a private sequence of some terminal.

    sequences:
      # An OSC: no end needed
      - start: '\e]1337;ReportSomething'
        answer:
          start: '\e]1337;Something='
      # A sequence of its own, with its own ends
      - start: '\e_Gi=1,a=q'
        end: ['\e\\', '^G']
        limit: 65536
        answer:
          start: '\e_Gi=1;'
          end: ['\e\\']

If `start` begins with `ESC [`, `ESC ]` or `ESC P`, the entry covers every
CSI, OSC or DCS that starts with it.  Those end where the terminal ends them,
so they take no `end` or `limit`.  Anything else is a sequence of its own.  It
runs to the first of its ends, or is just `start` if it has no `end`.  If
none of its ends turns up within `limit` bytes (4096 unless you say), pty
decides it was not that sequence after all and records it.  An `answer` is
written the same way.  pty already knows the one sequence of this kind I
needed, iPadSSH's `ropen` query and its `#ROPEN ... NEPOR#` answer.

Write these strings in single quotes, so YAML leaves the backslashes alone,
and pty decodes them itself:

    \e                ESC
    \a \b \f \n \r \t \v \\ \' \"
    \NNN              the byte with octal value NNN
    \xNN              the byte with hex value NN
    \uNNNN            the character U+NNNN, as UTF-8
    ^X                a control character: ^@ through ^_ (or ^a through ^z),
                      and ^? for DEL
    \^                a ^

(YAML's own double-quoted strings would turn `"\004"` into a NUL followed by
`04`, and `"\x9b"` into a two-byte character, which is why pty does it.)  A
mistake in a sequence, such as an `end` on an OSC or a start that overlaps
another one, stops pty at startup with a message saying which entry is wrong.

If `~/.pty/motd` exists, pty shows it before connecting you and waits for you
to press return.

## Files

Everything lives in `~/.pty`, which pty creates and insists is mode 0700.
Each session has a directory, `~/.pty/@NAME`, holding its socket, its pid,
title, last terminal size and ID, and its logs.  The client and server write
logs under `~/.pty/@NAME/log`, and anything logged before a session is chosen
goes in `~/.pty/log`.  Logs are rotated hourly and old ones are removed after
six hours.

Clients talk to the server over a unix domain socket in the session's
directory.  If a socket cannot be made there (the path is too long, or the
home directory is on a filesystem that cannot hold sockets), the server falls
back to TCP on 127.0.0.1.  The connection is then encrypted with a secret kept
in the session's directory, so only someone who can read that directory can
connect.

A session's server runs for as long as its shell does, so the client you run
is often newer than the server it talks to.  On connecting, the server tells
the client its protocol version and the client answers with its own, and
neither sends the other anything it is too old to understand.  A server
started before versions were added is treated as version 0: for example, the
client does not tell it about a clear sequence, so it goes on recording the
old screen.  A client older than the server prints one `Got message type 20`
line when it connects; it is harmless.

## When something goes wrong

* `--version` says which build of pty you are running: the commit it was
  built from, whether the source had changes that were not committed, the
  date of the binary's file, and the protocol version.  It describes the
  `pty` you ran, not the server of a session, which may be weeks older.
  It works in a session's shell too.
* `pty --ask server version`, run in a session, prints the same for that
  session's server.  A server too old to know the question answers
  `unknown`, and one from before `--ask` existed does not answer at all, so
  you are told there is no pty.
* `pty --ask client version` prints the same for the pty attached to the
  terminal you are typing in.  It says `noanswer` if that pty is too old to
  have told the server, and `unknown` if the server is too old to be asked.
* `-v` turns on verbose logging.
* `--debug` keeps the server in the foreground instead of putting it in the
  background, and `--debug_server` turns on the server's own debug output.
* `--hexdump=FILE` writes a hex dump of everything passing through the
  client: what you type, what is sent on to the shell, and what comes back.
* `^P : dump` writes a dump of every goroutine to the logs, which is how I
  find hangs.
* `--grok` sends `^H` instead of DEL for the backspace key.  I needed this
  for a program that hangs on DEL when it is not in the Mac's GUI login
  session.  It may help with anything else that is picky about backspace.

## License

Apache 2.0.  See LICENSE.
