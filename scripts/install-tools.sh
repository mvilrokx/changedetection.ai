#!/usr/bin/env bash
# Downloads the pinned linters and scanners into bin/ (make tools runs this). Every download must match the SHA-256
# below, copied from the vendor's published checksums: the release's checksums file, or for shellcheck and typos, which
# publish none, the digest GitHub shows on the release asset. To upgrade a tool, change its version and all four
# checksums together. Each tool has a native binary for linux and darwin on amd64 and arm64, so none needs Docker.
# govulncheck and shfmt are Go tools pinned in tools/go.mod instead, and go.sum verifies those.
# Each tool's case below lists the four platforms that the checks at the top allow, so it needs no default.
# shellcheck disable=SC2249
set -euo pipefail

bin_dir="$(cd "$(dirname "$0")/.." && pwd)/bin"

kernel="$(uname -s)"
case "${kernel}" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *)
    echo "Unsupported OS: ${kernel}" >&2
    exit 1
    ;;
esac
machine="$(uname -m)"
case "${machine}" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *)
    echo "Unsupported architecture: ${machine}" >&2
    exit 1
    ;;
esac
platform="${os}-${arch}"

tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT

sha256() {
  if command -v sha256sum >/dev/null; then
    sha256sum "$1" | cut -d ' ' -f 1
  else
    shasum -a 256 "$1" | cut -d ' ' -f 1
  fi
}

# fetch NAME VERSION URL SHA256 [MEMBER]: installs bin/NAME, unless that version is already there. MEMBER is the
# binary's path inside a .tar.gz; without it, the download is the binary itself.
fetch() {
  local name="$1" version="$2" url="$3" want="$4" member="${5:-}"
  local stamp="${bin_dir}/.${name}.version" work="${tmp}/${name}" installed="" got
  if [[ -f ${stamp} ]]; then
    read -r installed <"${stamp}"
  fi
  if [[ -x "${bin_dir}/${name}" && ${installed} == "${version}" ]]; then
    return
  fi
  echo "Installing ${name} ${version}"
  mkdir -p "${work}" "${bin_dir}"
  curl -fsSL --retry 3 -o "${work}/download" "${url}"
  got="$(sha256 "${work}/download")"
  if [[ ${got} != "${want}" ]]; then
    echo "Checksum mismatch for ${url}: expected ${want}, got ${got}" >&2
    exit 1
  fi
  if [[ -n ${member} ]]; then
    tar -xzf "${work}/download" -C "${work}"
    mv "${work}/${member}" "${bin_dir}/${name}"
  else
    mv "${work}/download" "${bin_dir}/${name}"
  fi
  chmod 0755 "${bin_dir}/${name}"
  echo "${version}" >"${stamp}"
}

install_golangci_lint() {
  local v=2.15.0 sha
  case "${platform}" in
    linux-amd64) sha=9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea ;;
    linux-arm64) sha=b4d8f17068b35ee6060cc2f69a16fb48740d706fbba81661c318649c114a6998 ;;
    darwin-amd64) sha=767b899a28285e88ded2823d5dcc4bc5ef681173eb2d80f029a7b17ee4ece3b8 ;;
    darwin-arm64) sha=d1e409481a8ca846c4bc97e781eb5cb1bd5c23353a0b3977a1cbda1b1b6447d5 ;;
  esac
  fetch golangci-lint "${v}" \
    "https://github.com/golangci/golangci-lint/releases/download/v${v}/golangci-lint-${v}-${platform}.tar.gz" \
    "${sha}" "golangci-lint-${v}-${platform}/golangci-lint"
}

install_hadolint() {
  local v=2.15.1 asset sha
  case "${platform}" in
    linux-amd64) asset=hadolint-linux-x86_64 sha=c7187db94eeeeca956519a6af171adc31453941a1e777961f6e680f697c8c507 ;;
    linux-arm64) asset=hadolint-linux-arm64 sha=f6198ef8090f404dbb771abfee086eb8c48ac177f30da7fd3510aca35b344b5d ;;
    darwin-amd64) asset=hadolint-macos-x86_64 sha=ffe9bb18b23d5ed1eae50237aecdbb523d016e96da0bd4e7aa432040acfc3fde ;;
    darwin-arm64) asset=hadolint-macos-arm64 sha=5c09f3213f8e40406abe048233d985eebef336d4a6a20021be47fadb6cf480a2 ;;
  esac
  fetch hadolint "${v}" "https://github.com/hadolint/hadolint/releases/download/v${v}/${asset}" "${sha}"
}

install_shellcheck() {
  local v=0.11.0 target sha
  case "${platform}" in
    linux-amd64) target=linux.x86_64 sha=b7af85e41cc99489dcc21d66c6d5f3685138f06d34651e6d34b42ec6d54fe6f6 ;;
    linux-arm64) target=linux.aarch64 sha=68a8133197a50beb8803f8d42f9908d1af1c5540d4bb05fdfca8c1fa47decefc ;;
    darwin-amd64) target=darwin.x86_64 sha=c2c15e08df0e8fbc374c335b230a7ee958c313fa5714817a59aa59f1aa594f51 ;;
    darwin-arm64) target=darwin.aarch64 sha=339b930feb1ea764467013cc1f72d09cd6b869ebf1013296ba9055ab2ffbd26f ;;
  esac
  fetch shellcheck "${v}" \
    "https://github.com/koalaman/shellcheck/releases/download/v${v}/shellcheck-v${v}.${target}.tar.gz" \
    "${sha}" "shellcheck-v${v}/shellcheck"
}

install_betterleaks() {
  local v=1.10.1 target sha
  case "${platform}" in
    linux-amd64) target=linux_x64 sha=c174b42d7aa60caf58c0c3e555c0e4bed01fe6b0d99a412bce777b5af4ce913e ;;
    linux-arm64) target=linux_arm64 sha=62a63199f9f61a6b5e5a6f58f048493db20fbc8c770014f4d903a4d97886e1bf ;;
    darwin-amd64) target=darwin_x64 sha=1ae2e3885d161918d8ad2e911e205e73f0d9ffba52c85b38126586c52d355ef4 ;;
    darwin-arm64) target=darwin_arm64 sha=ca91eb3b006f15478411f235b5e2712fb15cea74f6701ebadc2364efe0af1403 ;;
  esac
  fetch betterleaks "${v}" \
    "https://github.com/betterleaks/betterleaks/releases/download/v${v}/betterleaks_${v}_${target}.tar.gz" \
    "${sha}" betterleaks
}

install_grype() {
  local v=0.122.1 sha
  case "${platform}" in
    linux-amd64) sha=f1ba7e2917ee1395618de20a98da0aa7c0fb1788927797651047c50502a37538 ;;
    linux-arm64) sha=819e5be3d9516432fedb7b6b56df7306c3a16607606dfc05826eefbb00e471da ;;
    darwin-amd64) sha=8063aef11b52e6da342068aa6980e92f40b28849eff990c8375a0a8e6b6dfbc5 ;;
    darwin-arm64) sha=8bbb3c01695d1e954875cf9f7403c5d3cdb652caf763867955fad520e3cd6c00 ;;
  esac
  fetch grype "${v}" \
    "https://github.com/anchore/grype/releases/download/v${v}/grype_${v}_${os}_${arch}.tar.gz" \
    "${sha}" grype
}

install_osv_scanner() {
  local v=2.7.1 sha
  case "${platform}" in
    linux-amd64) sha=fb7dab19a8bd9bbe5c3189f09d4b7ee1820c9553a23bac202648a56efd2f6ee8 ;;
    linux-arm64) sha=983d22fbad9724514e3fcc6acc83b5fa64c5ffa6b0d9f510028f22c1b223ff81 ;;
    darwin-amd64) sha=b8420d5485ba792626315f1bf9a5a2046e971d38eea75bf9090c38852dbc3b1b ;;
    darwin-arm64) sha=b22c02877a811c8f78956e8643efa554932b7378f590d13f8e97d4e9448a29f3 ;;
  esac
  fetch osv-scanner "${v}" \
    "https://github.com/google/osv-scanner/releases/download/v${v}/osv-scanner_${os}_${arch}" "${sha}"
}

install_typos() {
  local v=1.53.0 target sha
  case "${platform}" in
    linux-amd64) target=x86_64-unknown-linux-musl sha=e9f7ad767336661a22b4977e929bdb8fef3d3d1ddb630e0cace651058e762681 ;;
    linux-arm64) target=aarch64-unknown-linux-musl sha=836dc050ba38f728ec8ed35ecb6d47d2959a8a6a9f22003c2dac0e08e605f7e6 ;;
    darwin-amd64) target=x86_64-apple-darwin sha=5324d78ad8e0ee0579e515fdfb473c5730b5c76ebbc3da99832f5c48bd08e3b2 ;;
    darwin-arm64) target=aarch64-apple-darwin sha=a4877e9ec7062dcd4115a65184c31452dbdc59f06e42c81e13a2230710d92717 ;;
  esac
  fetch typos "${v}" \
    "https://github.com/crate-ci/typos/releases/download/v${v}/typos-v${v}-${target}.tar.gz" "${sha}" typos
}

install_lefthook() {
  local v=2.2.4 target sha
  case "${platform}" in
    linux-amd64) target=Linux_x86_64 sha=77fd1a6b843dba7e6c609d53c9e38b61501045bf0a5244895a95b65dceb255ee ;;
    linux-arm64) target=Linux_arm64 sha=ef58fcd0c86ff402cb41b30db298d54856a23ecb516987857501c5b374b364dc ;;
    darwin-amd64) target=MacOS_x86_64 sha=54a458bc122256479c88e2b2dc59c914e698e11a0abc074ae5e022e155e182fd ;;
    darwin-arm64) target=MacOS_arm64 sha=1390fe469ffbe7464cb6febde0def687c1cc1684269431408e5d6be2d25e1e02 ;;
  esac
  fetch lefthook "${v}" \
    "https://github.com/evilmartians/lefthook/releases/download/v${v}/lefthook_${v}_${target}" "${sha}"
}

install_vale() {
  local v=3.29.0 target sha
  case "${platform}" in
    linux-amd64) target=Linux_64-bit sha=00356ae1bacd1160aa415664f3ed0d34ce9ef5319c61d31123a97366ea1a2f64 ;;
    linux-arm64) target=Linux_arm64 sha=ffff63b3aaf97ca3c7e0a0c5226a8ddf7c21f21f1695e40461b0037d2189ba74 ;;
    darwin-amd64) target=macOS_64-bit sha=5c983d634074ea0a7a9b40e6450dff1035f2b406a3f79b130ec4cddd8ff14675 ;;
    darwin-arm64) target=macOS_arm64 sha=62b0eb911aa9255ad4520afa5284d0b8a27f11eea5ffe40390a1eaaca9baab73 ;;
  esac
  fetch vale "${v}" \
    "https://github.com/vale-cli/vale/releases/download/v${v}/vale_${v}_${target}.tar.gz" "${sha}" vale
}

install_golangci_lint
install_hadolint
install_shellcheck
install_betterleaks
install_grype
install_osv_scanner
install_typos
install_lefthook
install_vale
