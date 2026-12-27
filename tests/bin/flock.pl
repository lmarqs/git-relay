# flock(1) for macOS, which has none: the subset the Bash server's scripts and their
# tests use. flock [-s|-x|-u] [-n] [-w SECONDS] FD
#            or: flock [-s|-x] [-n] [-w SECONDS] FILE COMMAND [ARG...]
# Exit 1 when the lock is not obtained, as util-linux does.
use strict;
use warnings;
use Fcntl qw(:flock O_RDONLY O_WRONLY O_CREAT);
use Time::HiRes qw(sleep time);

my ($op, $nonblock, $wait) = (LOCK_EX, 0, undef);
while (@ARGV && $ARGV[0] =~ /^-/) {
  my $o = shift @ARGV;
  last if $o eq '--';
  if    ($o eq '-s') { $op = LOCK_SH }
  elsif ($o eq '-x' || $o eq '-e') { $op = LOCK_EX }
  elsif ($o eq '-u') { $op = LOCK_UN }
  elsif ($o eq '-n') { $nonblock = 1 }
  elsif ($o eq '-w') { $wait = shift @ARGV }
  else { print STDERR "flock: unsupported option $o\n"; exit 64 }
}
@ARGV or do { print STDERR "flock: missing lock target\n"; exit 64 };

my $target = shift @ARGV;
my $fh;
if (!@ARGV && $target =~ /^\d+$/) {
  open($fh, '+<&=', $target) or open($fh, '<&=', $target) or do { print STDERR "flock: bad file descriptor $target\n"; exit 64 };
} else {
  $^F = 255;    # the lock's descriptor must survive exec
  sysopen($fh, $target, O_RDONLY | O_CREAT, 0666) or sysopen($fh, $target, O_RDONLY) or do { print STDERR "flock: cannot open lock file $target: $!\n"; exit 1 };
}

my $deadline = defined $wait ? time + $wait : undef;
while (1) {
  last if flock($fh, $op | ($op == LOCK_UN ? 0 : LOCK_NB));
  exit 1 if $nonblock || (defined $deadline && time >= $deadline);
  sleep(0.05);
}
exit 0 unless @ARGV;
exec { $ARGV[0] } @ARGV or do { print STDERR "flock: cannot run $ARGV[0]: $!\n"; exit 127 };
