pkgname=tailscale-multitail
pkgver=1.1.7
pkgrel=1
pkgdesc='Multi-tailnet host networking daemon and CLI'
arch=('x86_64')
url='https://github.com/kasama-jay/tailscale-multitail'
license=('LicenseRef-Unspecified')
depends=('systemd' 'iproute2')
options=('!strip' '!debug')
_archive="${pkgname}_${pkgver}_linux_amd64"
source=("${url}/releases/download/v${pkgver}/${_archive}.tar.gz")
sha256sums=('e45686bc119e7bf6729edbc74f15be7ee81429ec559e81fde0cbb0fe806461f5')

package() {
  cd "${srcdir}/${_archive}"

  install -Dm755 -t "${pkgdir}/usr/bin" tailscale-multitaild tsmultitail
  install -Dm644 -t "${pkgdir}/usr/lib/systemd/system" tailscale-multitail.service
  install -Dm644 -t "${pkgdir}/usr/share/doc/${pkgname}" README.md

  install -dm755 "${pkgdir}/usr/lib/sysusers.d" "${pkgdir}/usr/lib/tmpfiles.d"
  printf '%s\n' 'g tsmultitail -' > "${pkgdir}/usr/lib/sysusers.d/${pkgname}.conf"
  printf '%s\n' 'd /etc/tailscale-multitail 0750 root tsmultitail -' > "${pkgdir}/usr/lib/tmpfiles.d/${pkgname}.conf"
}
