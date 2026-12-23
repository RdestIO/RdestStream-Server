#!/bin/bash
# sets.sh a|b|c — publisher timeline of one corpus set (run inside the pub
# container of compose.yml; a also fills set d). Every start/stop is logged
# with UTC time to /logs/events.log.
set -u

pub() { /gen/publish.sh "$@"; }
stop() { # stop LABEL INT|KILL — signal the publisher and wait for it to exit
  local pid
  pid=$(cat "/tmp/$1.pid")
  kill "-$2" "$pid" 2>/dev/null || true
  echo "$(date -u +%H:%M:%S.%N) stop $1 $2" >> /logs/events.log
  for _ in $(seq 50); do
    { kill -0 "$pid" 2>/dev/null && ! grep -q '^[0-9]* ([^)]*) Z' "/proc/$pid/stat" 2>/dev/null; } || return 0
    sleep 0.05
  done
  kill -KILL "$pid" 2>/dev/null || true
}
gap() { echo "$(date -u +%H:%M:%S.%N) gap $1" >> /logs/events.log; sleep "$1"; }

HD=1280x720
case $1 in
a)
  A="spikea spiked"
  pub P01 $HD 1 0 $A; sleep 20;  stop P01 KILL                 # gap ~0
  pub P02 $HD 1 0 $A; sleep 1.2; stop P02 KILL; gap 1          # short
  pub P03 $HD 1 0 $A; sleep 45;  stop P03 INT;  gap 2
  pub P04 $HD 1 0 $A; sleep 0.8; stop P04 KILL; gap 0.5        # short
  pub P05 $HD 1 0 $A; sleep 120; stop P05 KILL; gap 15         # 2 min
  pub P06 $HD 1 0 $A; sleep 5                                  # overlap: P07 takes over
  pub P07 $HD 1 1 $A; sleep 1.5; stop P06 KILL; stop P07 KILL; gap 1  # no key frame
  pub P08 $HD 1 0 $A; sleep 30;  stop P08 KILL; gap 25
  pub P09 $HD 1 0 $A; sleep 10;  stop P09 INT;  gap 2
  pub P10 $HD 1 0 $A; sleep 3                                  # overlap: P11 takes over
  pub P11 $HD 1 0 $A; sleep 60;  stop P10 KILL; stop P11 KILL; gap 12
  pub P12 $HD 1 0 $A; sleep 1;   stop P12 KILL; gap 1.5        # short
  pub P13 $HD 1 0 $A; sleep 8;   stop P13 KILL; gap 0.2
  pub P14 $HD 1 0 $A; sleep 25;  stop P14 KILL; gap 1
  pub P15 $HD 1 0 $A; sleep 40                                 # overlap: P16 takes over
  pub P16 $HD 1 0 $A; sleep 15;  stop P15 KILL; stop P16 INT
  ;;
b) # resolution change at Q03
  pub Q01 $HD 1 0 spikeb;     sleep 15; stop Q01 KILL; gap 1
  pub Q02 $HD 1 0 spikeb;     sleep 10; stop Q02 KILL; gap 1
  pub Q03 960x540 1 0 spikeb; sleep 10; stop Q03 KILL; gap 1
  pub Q04 $HD 1 0 spikeb;     sleep 10; stop Q04 INT
  ;;
c) # audio removed at R03, added back at R04
  pub R01 $HD 1 0 spikec; sleep 10; stop R01 KILL; gap 1
  pub R02 $HD 1 0 spikec; sleep 8;  stop R02 KILL; gap 1
  pub R03 $HD 0 0 spikec; sleep 8;  stop R03 KILL; gap 1
  pub R04 $HD 1 0 spikec; sleep 8;  stop R04 INT
  ;;
esac
echo "$(date -u +%H:%M:%S.%N) done $1" >> /logs/events.log
