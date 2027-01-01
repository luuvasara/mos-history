#!/bin/bash
# Runs inside the container of run.sh.
set -u
cd /root/h || exit 1
pass=0 fail=0
ok() { echo "PASS $*"; pass=$((pass + 1)); }
ko() { echo "FAIL $*"; fail=$((fail + 1)); }
is() { if [ "$2" = "$3" ]; then ok "$1 ($2)"; else ko "$1: got '$2', want '$3'"; fi; }
has() { case $2 in *"$3"*) ok "$1" ;; *) ko "$1: '$3' not in: $(head -c 400 <<<"$2")" ;; esac; }
P=/usr/bin/plugins/mos-history
b64() { printf '%s' "$1" | base64 -w0 | tr '+/' '-_' | tr -d =; }
points() { "$P" data "$(b64 "{\"ids\":[\"$1\"],\"range\":\"1h\"}")" | jq '[.series[0].avg[] | select(. != null)] | length'; }
pid() { cat /run/mos-history/pid; }
alive() { [ -n "$(pid 2>/dev/null)" ] && [ -d "/proc/$(pid)" ] && grep -q mos-history "/proc/$(pid)/cmdline"; }
ticks() { awk '{print $14 + $15 + $16 + $17}' "/proc/$(pid)/stat"; }

mkdir -p /boot/config/system /boot/optional/plugins/history /var/mos /usr/local/bin
echo '[{"name":"pool","type":"xfs","config":{"usage_alert":{"warning":80}}},{"name":"absent","type":"xfs"}]' >/boot/config/pools.json
echo '{"enabled":true,"mode":"netclient","monitor":{"upsname":"ups","host":"127.0.0.1","port":3493}}' >/boot/config/system/nut.json
printf '#!/bin/sh\nprintf "ups.load: 23\\nbattery.charge: 97\\nbattery.charge.low: 10\\nbattery.runtime: 1200\\ninput.voltage: 231\\n"\n' >/usr/local/bin/upsc
printf '#!/bin/sh\necho "$*" >>/root/h/sensors.calls\necho %s\n' "'{\"coretemp-isa-0000\":{\"Core 0\":{\"temp1_input\":45,\"temp1_max\":80}}}'" >/usr/local/bin/sensors
chmod 755 /usr/local/bin/upsc /usr/local/bin/sensors
: >sensors.calls

dpkg -i dist/*.deb >/dev/null || { ko "install of the package"; exit 1; }
ok "the package installs on MOS's root file system"
is "the card is offered" "$(jq .widget /var/www/mos-plugins/history/manifest.json)" true
for f in remoteEntry.js icon.png; do is "page file $f" "$(test -s /var/www/mos-plugins/history/$f && echo there)" there; done

# As MOS does at boot: the output goes into a pipe, which must close.
if (set -o pipefail; timeout 20 bash -c '. ./functions; mos_start' 2>&1 | cat); then ok "mos_start returns and leaves no pipe open"; else ko "mos_start hangs"; fi
sleep 2
alive && ok "the sampler runs" || { ko "no sampler: $(cat /run/mos-history/log)"; exit 1; }
is "a second start adds none" "$($P start; pgrep -c -x mos-history)" 1
sleep 50
list=$($P list)
ids=$(jq -r '.series[].id' <<<"$list")
for want in cpu mem.used ups.load ups.charge ups.runtime ups.input pool.pool; do
	grep -qx "$want" <<<"$ids" && ok "reads $want" || ko "no $want in: $ids"
done
[ "$(points cpu)" -ge 2 ] && ok "processor has points" || ko "processor points: $(points cpu)"
is "memory only by default" "$(jq -r '.settings.folder' <<<"$list") $(find /mnt -name 'mos-history.bin*' | wc -l)" " 0"
is "an absent pool is not listed" "$(grep -c '^pool.absent$' <<<"$ids")" 0
if [ -d /sys/class/hwmon ] && ls /sys/class/hwmon/*/name >/dev/null 2>&1; then
	is "sensors is never called bare or for disks" "$(grep -cvE '^-j( [A-Za-z0-9_]+-\*)+$' sensors.calls) $(grep -c drivetemp sensors.calls)" "0 0"
fi

out=$($P save "$(b64 '{"folder":"/etc/history","interval":60}')" 2>&1) && ko "a folder outside the pools was taken" || has "a folder outside the pools is refused" "$out" "inside a pool"
out=$($P save "$(b64 '{"folder":"/mnt/absent/h","interval":60}')" 2>&1) && ko "a folder with no pool was taken" || has "a folder with no pool is refused" "$out" "no pool is mounted"
$P save "$(b64 '{"folder":"/mnt/pool/history","interval":60,"card":["cpu"]}')" >/dev/null && ok "settings saved" || ko "settings not saved"
touch /root/h/marker
sleep 1
is "nothing saved before the interval" "$(find /mnt -name 'mos-history.bin*' | wc -l)" 0
is "save now" "$($P now | jq -r .saving)" ""
is "one file, for root alone" "$(stat -c '%a %U' /mnt/pool/history/mos-history.bin)" "600 root"
is "nothing on the stick after the settings" "$(find /boot -type f -newer /root/h/marker | wc -l)" 0
before=$(points cpu)

$P stop
is "stopped" "$(pgrep -c -x mos-history)" 0
out=$($P list 2>&1) && ko "an answer without a sampler" || has "without a sampler the page is told" "$out" "not running"
sleep 47
$P start
sleep 33
after=$(points cpu)
[ "$after" -ge $((before + 1)) ] && ok "the history is there after a new start ($before, then $after points)" || ko "history lost: $before, then $after"
gap=$($P data "$(b64 '{"ids":["cpu"],"range":"1h"}')" | jq '.series[0].avg | until(length == 0 or .[0] != null; .[1:]) | [.[] | select(. == null)] | length')
[ "$gap" -ge 2 ] && ok "the time it was off is a gap ($gap empty points)" || ko "no gap: $gap"

$P stop
$P start && $P stop
sleep 1
is "a stop right after a start leaves no sampler" "$(pgrep -c -x mos-history)" 0
$P start
sleep 17

# A full pool.
head -c 8192 /dev/zero >/mnt/tiny/filler
$P save "$(b64 '{"folder":"/mnt/tiny","interval":60}')" >/dev/null 2>&1 && ko "the root of a pool was taken" || ok "the root of a pool is refused"
rm /mnt/tiny/filler && mkdir /mnt/tiny/h && head -c 8192 /dev/zero >/mnt/tiny/filler 2>/dev/null
$P save "$(b64 '{"folder":"/mnt/tiny/h","interval":60}')" >/dev/null
has "a full pool is said" "$($P now | jq -r .saving)" "full"
is "and no half file is left" "$(find /mnt/tiny/h -type f | wc -l)" 0
alive && ok "the sampler goes on" || ko "the sampler died"

# A damaged file.
$P save "$(b64 '{"folder":"/mnt/pool/history","interval":60}')" >/dev/null
$P stop
echo broken >/mnt/pool/history/mos-history.bin
$P start
sleep 17
has "a damaged file is said" "$($P list | jq -r .note)" "damaged"
is "and set aside" "$(cat /mnt/pool/history/mos-history.bin.damaged)" broken

# An update restarts the sampler and keeps the history: the stop saves it.
old=$(pid)
bash -c '. ./functions; plugin_update' >/dev/null 2>&1
sleep 17
[ "$(pid)" != "$old" ] && alive && ok "an update starts the new program" || ko "not restarted"
[ "$(points cpu)" -ge 2 ] && ok "and keeps the history" || ko "history lost at the update"

# Cost, with the image's own sensors program on this machine's chips.
rm /usr/local/bin/sensors
$P restart
sleep 20
a=$(ticks) n=300
sleep $n
b=$(ticks)
hz=$(getconf CLK_TCK)
echo "COST $($P list | jq '.series | length') readings; processor $(awk -v d=$((b - a)) -v h="$hz" -v s=$n 'BEGIN{printf "%.3f %% of one core (%.2f s in %d s, children included)", 100*d/h/s, d/h, s}'); $(grep VmRSS "/proc/$(pid)/status" | tr -s ' \t' ' ')"
$P now >/dev/null
echo "COST saved file $(stat -c %s /mnt/pool/history/mos-history.bin) bytes"

bash -c '. ./functions; uninstall'
is "uninstall stops the sampler" "$(pgrep -c -x mos-history)" 0
is "and clears memory" "$(test -e /run/mos-history && echo there || echo gone)" gone
is "and leaves the saved history" "$(test -s /mnt/pool/history/mos-history.bin && echo there)" there
echo "=== $pass PASS, $fail FAIL"
[ "$fail" = 0 ]
