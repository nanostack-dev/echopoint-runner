#!/bin/bash
# The fonts of an image with Chromium, for a build stage on Debian after apt-get update. The runner's
# Dockerfile.browser and the one of Echopoint Cloud both run it, so a page looks the same on both.
# Every font may be redistributed: Liberation and Noto are OFL-1.1, WenQuanYi Micro Hei is Apache-2.0.
set -euo pipefail
here=$(dirname "$(readlink -f "$0")")

apt-get install -y --no-install-recommends fonts-liberation fonts-noto-color-emoji

# Only the files that a page needs: the whole packages have 200 fonts more, 13 MB to download.
work=$(mktemp -d)
cd "$work"
apt-get download fonts-noto-core fonts-wqy-microhei
for package in *.deb; do dpkg-deb --extract "$package" files; done
cd files
cp --parents usr/share/fonts/truetype/noto/NotoSans{Arabic,Devanagari,Thai}-{Regular,Bold}.ttf \
    usr/share/fonts/truetype/wqy/wqy-microhei.ttc \
    usr/share/doc/fonts-{noto-core,wqy-microhei}/copyright /
mkdir -p /etc/fonts
cp "$here/fonts.conf" /etc/fonts/fonts.conf
chmod 644 /etc/fonts/fonts.conf
cd /
rm -r "$work"
