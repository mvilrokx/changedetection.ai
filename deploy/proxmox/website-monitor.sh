#!/usr/bin/env bash
# Creates a Debian 13 LXC on a Proxmox VE host and installs the website monitor in it, in the style of
# community-scripts.org. Run it as root in the Proxmox VE shell:
#
#   bash -c "$(curl -fsSL https://raw.githubusercontent.com/mvilrokx/changedetection.ai/main/deploy/proxmox/website-monitor.sh)"
#
# It asks whether to use the default settings or to change them, and asks for your Claude API key. For an install
# without questions, set these beforehand: var_ctid, var_hostname, var_cpu, var_ram (MB), var_disk (GB), var_bridge,
# var_ip ("dhcp", or an address such as 192.168.1.50/24), var_gateway, var_storage, var_template_storage and
# var_api_key. Setting var_api_key, even to "", skips the questions.
set -euo pipefail

repo=mvilrokx/changedetection.ai
title="Website monitor LXC"

yellow=$'\e[33m' green=$'\e[32m' red=$'\e[31m' bold=$'\e[1m' plain=$'\e[0m'
info() { printf ' %s...%s %s\n' "${yellow}" "${plain}" "$1"; }
ok() { printf ' %sok%s  %s\n' "${green}" "${plain}" "$1"; }
die() {
  printf ' %sERROR%s %s\n' "${red}" "${plain}" "$1" >&2
  exit 1
}

# whiptail draws on the terminal and prints the answer on stderr, so the descriptors swap to capture it. Cancel, Esc
# and No all stop the script.
ask() { whiptail --backtitle "${title}" "$@" 3>&1 1>&2 2>&3 || die "Cancelled."; }
input() { ask --title "$1" --inputbox "$2" 10 70 "$3"; }

# The first active storage that holds content, such as rootdir for container disks or vztmpl for templates.
first_storage() {
  local list
  list=$(pvesm status --content "$1" --enabled 1)
  awk 'NR > 1 && $3 == "active" { print $1; exit }' <<<"${list}"
}

choose_storage() {
  local content=$1 what=$2 list names=() header=true
  list=$(pvesm status --content "${content}" --enabled 1)
  while read -r name _ status _; do
    if [[ ${header} == true ]]; then
      header=false
      continue
    fi
    [[ ${status} == active ]] && names+=("${name}" "")
  done <<<"${list}"
  ((${#names[@]} > 0)) || die "No active storage holds ${what}."
  ask --title "Storage" --menu "Where should ${what} go?" 16 70 6 "${names[@]}"
}

advanced_settings() {
  ctid=$(input "Container ID" "The container's ID:" "${ctid}")
  hostname=$(input "Hostname" "The container's hostname:" "${hostname}")
  cpu=$(input "CPU" "CPU cores:" "${cpu}")
  ram=$(input "Memory" "Memory in MB. Chromium may use up to 2048 of it:" "${ram}")
  disk=$(input "Disk" "Disk size in GB:" "${disk}")
  bridge=$(input "Network" "The bridge to connect to:" "${bridge}")
  ip=$(input "Network" "dhcp, or a fixed address with its prefix, such as 192.168.1.50/24:" "${ip}")
  if [[ ${ip} != dhcp ]]; then
    gateway=$(input "Network" "The gateway's address:" "${gateway}")
  fi
  storage=$(choose_storage rootdir "the container's disk")
  template_storage=$(choose_storage vztmpl "the Debian template")
}

validate() {
  [[ ${ctid} =~ ^[0-9]+$ ]] || die "The container ID must be a number: ${ctid}"
  pvesh get /cluster/nextid --vmid "${ctid}" >/dev/null 2>&1 || die "The container ID ${ctid} is already in use."
  [[ ${hostname} =~ ^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$ ]] || die "Not a valid hostname: ${hostname}"
  for n in "${cpu}" "${ram}" "${disk}"; do
    [[ ${n} =~ ^[1-9][0-9]*$ ]] || die "CPU, memory and disk must be whole numbers: ${n}"
  done
  if [[ ${ip} != dhcp ]]; then
    [[ ${ip} =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}/[0-9]{1,2}$ ]] || die "Give the address with its prefix, such as 192.168.1.50/24: ${ip}"
    [[ -n ${gateway} ]] || die "A fixed address needs a gateway."
  fi
  [[ -n ${storage} && -n ${template_storage} ]] || die "No active storage found for the container or its template."
}

wait_for_network() {
  for _ in {1..60}; do
    if pct exec "${ctid}" -- getent hosts github.com >/dev/null 2>&1; then return; fi
    sleep 1
  done
  die "The container has no network after a minute. Check the bridge and the address."
}

[[ ${EUID} -eq 0 ]] || die "Run this as root in the Proxmox VE shell."
for command in pct pveam pvesh pvesm whiptail; do
  command -v "${command}" >/dev/null || die "${command} is missing, so this isn't a Proxmox VE host. Run this in its shell."
done

ctid=${var_ctid:-$(pvesh get /cluster/nextid)}
hostname=${var_hostname:-website-monitor}
cpu=${var_cpu:-2}
ram=${var_ram:-3072}
disk=${var_disk:-8}
bridge=${var_bridge:-vmbr0}
ip=${var_ip:-dhcp}
gateway=${var_gateway:-}
storage=${var_storage:-$(first_storage rootdir)}
template_storage=${var_template_storage:-$(first_storage vztmpl)}

printf '\n %s%s%s\n\n' "${bold}" "${title}" "${plain}"
if [[ -z ${var_api_key+set} ]]; then
  choice=$(ask --title "Settings" --menu "Use the default settings, or change them?" 12 70 2 \
    default "Default: ${cpu} CPU, ${ram} MB, ${disk} GB, DHCP on ${bridge}" \
    advanced "Advanced: choose each setting")
  [[ ${choice} == advanced ]] && advanced_settings
  api_key=$(ask --title "Claude API key" --passwordbox \
    "Your Claude API key, from console.anthropic.com. Leave it empty to add it later; AI features stay off until then." \
    10 70)
else
  api_key=${var_api_key}
fi
validate

summary="Container ${ctid} (${hostname}): ${cpu} CPU, ${ram} MB, ${disk} GB on ${storage}, ${ip} on ${bridge}"
if [[ -z ${var_api_key+set} ]]; then
  ask --title "Create the container?" --yesno "${summary}" 10 70
fi
info "${summary}"

info "Finding the newest Debian 13 template"
pveam update >/dev/null
available=$(pveam available --section system)
# Proxmox lists a template for each architecture. A container can only run the host's.
arch=$(dpkg --print-architecture)
template=$(awk -v arch="${arch}" '$2 ~ "^debian-13-standard_.*_" arch "\\.tar\\." { print $2 }' <<<"${available}" \
  | sort -V | tail -n 1)
[[ -n ${template} ]] || die "Proxmox lists no Debian 13 template for ${arch}. Check the host's internet connection."
stored=$(pveam list "${template_storage}")
if ! grep -qF "${template}" <<<"${stored}"; then
  info "Downloading ${template}"
  pveam download "${template_storage}" "${template}" >/dev/null
fi
ok "Using ${template}"

# If anything fails from here on, the container stays for a look inside.
# The API key's file on the host is removed whatever happens.
created=false
key_file=""
trap 'status=$?; rm -f "${key_file}"; if [[ ${status} -ne 0 && ${created} == true ]]; then
  echo " Container ${ctid} is kept so you can look inside: pct enter ${ctid}. To remove it: pct destroy ${ctid} --purge" >&2
fi' EXIT

info "Creating container ${ctid}"
net="name=eth0,bridge=${bridge},ip=${ip}"
[[ -n ${gateway} ]] && net+=",gw=${gateway}"
# Unprivileged, with nesting: Chromium's sandbox and systemd's service sandboxes need namespaces inside the container.
pct create "${ctid}" "${template_storage}:vztmpl/${template}" \
  --hostname "${hostname}" --cores "${cpu}" --memory "${ram}" --swap 512 \
  --rootfs "${storage}:${disk}" --net0 "${net}" \
  --unprivileged 1 --features nesting=1 --onboot 1 --ostype debian --tags website-monitor >/dev/null
created=true
pct start "${ctid}"
wait_for_network
ok "Created container ${ctid}"

info "Installing curl in the container"
# pct exec passes on this shell's locale, which the container may lack. With C.UTF-8, apt doesn't warn about it.
pct exec "${ctid}" -- env LC_ALL=C.UTF-8 bash -c \
  'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl ca-certificates >/dev/null'

info "Downloading and installing the newest release"
# The key travels as a file only root can read, so it never shows in a process list. A pipe into pct exec isn't
# reliable: on a terminal, lxc-attach may read from the terminal instead.
key_file=$(mktemp)
printf '%s' "${api_key}" >"${key_file}"
pct push "${ctid}" "${key_file}" /root/anthropic-api-key --perms 0600
rm -f "${key_file}"
# The container's shell expands these, not this one.
# shellcheck disable=SC2016
pct exec "${ctid}" -- env REPO="${repo}" bash -c '
  set -euo pipefail
  ANTHROPIC_API_KEY=$(cat /root/anthropic-api-key)
  rm -f /root/anthropic-api-key
  export ANTHROPIC_API_KEY
  arch=$(dpkg --print-architecture)
  dir=$(mktemp -d)
  curl --fail --silent --show-error --location \
    "https://github.com/${REPO}/releases/latest/download/website-monitor_linux_${arch}.tar.gz" | tar -xz -C "${dir}"
  "${dir}/website-monitor/install.sh"
  rm -rf "${dir}"'
if [[ -n ${api_key} ]] \
  && ! pct exec "${ctid}" -- grep -q '^ANTHROPIC_API_KEY=.' /etc/website-monitor/website-monitor.env; then
  die "The API key didn't reach the container. Add it to /etc/website-monitor/website-monitor.env there."
fi

addresses=$(pct exec "${ctid}" -- hostname -I)
printf '\n %sThe website monitor runs at http://%s:9999%s\n\n' "${green}" "${addresses%% *}" "${plain}"
echo " To update it later, open the container's console (pct enter ${ctid}) and run: update"
if [[ -z ${api_key} ]]; then
  echo " To turn on AI features, set ANTHROPIC_API_KEY in /etc/website-monitor/website-monitor.env in the container,"
  echo " then run: systemctl restart website-monitor"
fi
