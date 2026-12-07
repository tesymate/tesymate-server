#!/usr/bin/env bash
# Publishes a simulated DC fast charge (20% -> 80%, Supercharger-like taper) to TeslaMate's MQTT
# topics, for developing live screens without a charging car. Values are retained, like
# TeslaMate publishes them. Never point this at a broker your real TeslaMate uses.
#
# Usage: scripts/simulate-charge.sh [seconds-per-percent]
# Env:   MQTT_PUB   command that publishes one message (default: local mosquitto_pub)
#        CAR_ID     TeslaMate car id (default: 1)
#        NAMESPACE  TeslaMate MQTT_NAMESPACE, if any
# Example with a compose service named "mosquitto":
#   MQTT_PUB="docker compose exec -T mosquitto mosquitto_pub" scripts/simulate-charge.sh 1
set -euo pipefail

step=${1:-2}
car=${CAR_ID:-1}
prefix="teslamate${NAMESPACE:+/$NAMESPACE}/cars/$car"
read -r -a pubcmd <<< "${MQTT_PUB:-mosquitto_pub}"

pub() { "${pubcmd[@]}" -r -t "$prefix/$1" -m "$2"; }

pub plugged_in true
pub charge_port_door_open true
pub charge_limit_soc 80
pub charger_phases ""   # empty = DC fast charging
pub shift_state ""
pub state charging
pub charging_state Charging

soc=20
added=0
while [ "$soc" -le 80 ]; do
  if [ "$soc" -le 40 ]; then kw=$((165 + RANDOM % 8)); else kw=$((170 - (soc - 40) * 3 + RANDOM % 5)); fi
  volts=$((360 + soc))
  amps=$((kw * 1000 / volts))
  added=$(awk -v a="$added" -v k="$kw" 'BEGIN{printf "%.2f", a + k/60}')
  pub battery_level "$soc"
  pub usable_battery_level "$soc"
  pub rated_battery_range_km "$(awk -v s="$soc" 'BEGIN{printf "%.1f", s*4.2}')"
  pub charger_power "$kw"
  pub charger_voltage "$volts"
  pub charger_actual_current "$amps"
  pub charge_energy_added "$added"
  pub time_to_full_charge "$(awk -v s="$soc" 'BEGIN{printf "%.2f", (80-s)/60}')"
  soc=$((soc + 1))
  sleep "$step"
done

pub charging_state Complete
pub state online
pub charger_power 0
pub charger_actual_current 0
pub time_to_full_charge 0
