#!/usr/bin/env bash
# Publishes a simulated drive with navigation to TeslaMate's MQTT topics, for developing live
# screens without driving: a drive across Ankara with acceleration, cruising, braking with
# regeneration, an elevation profile and a counting-down ETA. The distance covered matches the
# published speeds (about 65 km/h on average), so trip totals look realistic at any step size. Values are retained, like
# TeslaMate publishes them. Never point this at a broker your real TeslaMate uses.
#
# Usage: scripts/simulate-drive.sh [seconds-per-step]
# Env:   MQTT_PUB, CAR_ID, NAMESPACE as in simulate-charge.sh
set -euo pipefail

step=${1:-1}
car=${CAR_ID:-1}
prefix="teslamate${NAMESPACE:+/$NAMESPACE}/cars/$car"
read -r -a pubcmd <<< "${MQTT_PUB:-mosquitto_pub}"
pub() { "${pubcmd[@]}" -r -t "$prefix/$1" -m "$2"; }

steps=90
from_lat=39.9470; from_lng=32.7550   # west
to_lat=39.9300;   to_lng=32.8550     # east
battery=62
# fraction of the ~8.6 km line that the car can cover at ~65 km/h in steps x step seconds
scale=$(awk -v s="$step" -v n="$steps" 'BEGIN{k = s*n*65/3600/8.6; printf "%.4f", (k > 1 ? 1 : k)}')

pub charging_state Disconnected
pub plugged_in false
# battery and position first, so the session's first sample has the starting values
pub battery_level "$battery"
pub rated_battery_range_km "$(awk -v b="$battery" 'BEGIN{printf "%.1f", b*4.2}')"
pub location "{\"latitude\":$from_lat,\"longitude\":$from_lng}"
pub state driving
pub shift_state D
for i in $(seq 0 $steps); do
  f=$(awk -v i="$i" -v n="$steps" 'BEGIN{printf "%.4f", i/n}')
  # speed profile: accelerate, cruise with variation, brake to a stop
  speed=$(awk -v f="$f" -v r="$RANDOM" 'BEGIN{
    if (f < .15) s = f/.15*70; else if (f > .9) s = (1-f)/.1*70; else s = 70 + 15*sin(f*20) + (r%7);
    printf "%d", (s < 0 ? 0 : s) }')
  power=$(awk -v f="$f" -v s="$speed" 'BEGIN{
    if (f < .15) p = 60 + s*.8; else if (f > .9) p = -35 - s*.3; else p = 8 + s*.18 + 20*sin(f*20);
    printf "%d", p }')
  lat=$(awk -v f="$f" -v k="$scale" -v a="$from_lat" -v b="$to_lat" 'BEGIN{printf "%.6f", a + ((b-a)*f + .004*sin(f*9))*k}')
  lng=$(awk -v f="$f" -v k="$scale" -v a="$from_lng" -v b="$to_lng" 'BEGIN{printf "%.6f", a + (b-a)*f*k}')
  elev=$(awk -v f="$f" 'BEGIN{printf "%d", 880 + 60*sin(f*5) + 25*f}')
  left=$(awk -v f="$f" 'BEGIN{printf "%.2f", (1-f)*5.6}')        # miles
  mins=$(awk -v f="$f" 'BEGIN{printf "%.1f", (1-f)*14}')
  # range used follows distance (~1.2 km of rated range per km driven, about 180 Wh/km)
  range=$(awk -v f="$f" -v k="$scale" -v b0="$battery" 'BEGIN{printf "%.1f", b0*4.2 - f*8.6*k*1.2}')
  level=$(awk -v r="$range" 'BEGIN{printf "%d", r/4.2}')
  pub location "{\"latitude\":$lat,\"longitude\":$lng}"
  pub speed "$speed"; pub power "$power"; pub elevation "$elev"; pub heading 95
  pub battery_level "$level"; pub rated_battery_range_km "$range"
  pub active_route "{\"destination\":\"Home\",\"energy_at_arrival\":$((level - 1)),\"miles_to_arrival\":$left,\"minutes_to_arrival\":$mins,\"traffic_minutes_delay\":1.5,\"location\":{\"latitude\":$to_lat,\"longitude\":$to_lng},\"error\":null}"
  sleep "$step"
done
pub speed ""; pub power 0
pub shift_state P
pub state online
pub active_route '{"error":"No active route available"}'
