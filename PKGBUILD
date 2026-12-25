pkgname=tailscale-multitail
pkgver=1.1.4
pkgrel=1
pkgdesc='Multi-tailnet host networking daemon and CLI'
arch=('x86_64')
url='https://github.com/kasama-jay/tailscale-multitail'
license=('LicenseRef-Unspecified')
depends=('systemd' 'iproute2')
options=('!strip' '!debug')
_archive="${pkgname}_${pkgver}_linux_amd64"
source=("${url}/releases/download/v${pkgver}/${_archive}.tar.gz")
sha256sums=('31feef40c88dd2a5fc4942e2c54ad6c9143a13bb15f41e0aea2b2d4400a7d043')

package() {
  cd "${srcdir}/${_archive}"

  install -Dm755 -t "${pkgdir}/usr/bin" tailscale-multitaild tsmultitail
  install -Dm644 -t "${pkgdir}/usr/lib/systemd/system" tailscale-multitail.service
  install -Dm644 -t "${pkgdir}/usr/share/doc/${pkgname}" README.md

  install -dm755 "${pkgdir}/usr/lib/sysusers.d" "${pkgdir}/usr/lib/tmpfiles.d"
  printf '%s\n' 'g tsmultitail -' > "${pkgdir}/usr/lib/sysusers.d/${pkgname}.conf"
  printf '%s\n' 'd /etc/tailscale-multitail 0750 root tsmultitail -' > "${pkgdir}/usr/lib/tmpfiles.d/${pkgname}.conf"
}
