#!/bin/bash
# publish.sh LABEL SIZE AUDIO DROPKEY PATH...
#   Starts one RTSP publisher session in the background (pid in /tmp/LABEL.pid,
#   log in /logs/LABEL.log): H.264 baseline 15 fps ~1.5 Mbit/s, GOP 30, a white
#   160x160 flash on frame n%15==0 and, with AUDIO=1, Opus with a 50 ms 1 kHz
#   beep at every whole second of the same clock. DROPKEY=1 drops every key
#   frame (a session that never sends one). Several PATHs: one tee output each.
#   RTSP_BASE is the server address, with credentials if it needs them
#   (default rtsp://mediamtx:8554, the recjoincorpus stack).
set -eu
label=$1 size=$2 audio=$3 dropkey=$4
shift 4
base=${RTSP_BASE:-rtsp://mediamtx:8554}
mkdir -p /logs

font=/usr/share/fonts/truetype/dejavu/DejaVuSansMono-Bold.ttf
fg=/tmp/$label.filter
cat > "$fg" <<EOF
[0:v]drawbox=x=0:y=0:w=160:h=160:color=black:t=fill,
drawbox=x=0:y=0:w=160:h=160:color=white:t=fill:enable='eq(mod(n,15),0)',
drawtext=fontfile=$font:fontsize=56:fontcolor=yellow:box=1:boxcolor=black@0.85:x=180:y=20:text='$label n=%{frame_num}',
drawtext=fontfile=$font:fontsize=36:fontcolor=white:box=1:boxcolor=black@0.85:x=180:y=96:text='t=%{pts\:hms} wall=%{localtime\:%H%M%S}'[v]
EOF

outs=""
for p in "$@"; do
  outs="$outs${outs:+|}[f=rtsp:rtsp_transport=tcp]$base/$p"
done

args=(-hide_banner -nostats -loglevel info
  -re -f lavfi -i "testsrc2=size=$size:rate=15")
beep='if(lt(mod(t\,1)\,0.05)\,0.5*sin(2*PI*1000*t)\,0)'
if [ "$audio" = 1 ]; then
  args+=(-re -f lavfi -i "aevalsrc=exprs=$beep|$beep:s=48000")
fi
args+=(-filter_complex_script "$fg" -map '[v]')
[ "$audio" = 1 ] && args+=(-map 1:a)
args+=(-c:v libx264 -profile:v baseline -preset veryfast -tune zerolatency -pix_fmt yuv420p
  -b:v 1500k -maxrate 1500k -bufsize 1500k -g 30 -keyint_min 30 -sc_threshold 0 -r 15
  -flags:v +global_header)
[ "$dropkey" = 1 ] && args+=(-bsf:v noise=drop=key)
[ "$audio" = 1 ] && args+=(-c:a libopus -b:a 64k -ar 48000 -ac 2)
args+=(-f tee "$outs")

ffmpeg "${args[@]}" > "/logs/$label.log" 2>&1 &
echo $! > "/tmp/$label.pid"
echo "$(date -u +%H:%M:%S.%N) start $label size=$size audio=$audio dropkey=$dropkey paths=$*" >> /logs/events.log
