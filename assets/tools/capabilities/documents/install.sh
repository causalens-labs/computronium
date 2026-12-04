#!/bin/sh
# Installs headless LibreOffice, PDF tools and OCR from apt; the -nogui packages and no recommends keep the image small.
set -eu
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
  libreoffice-core-nogui libreoffice-writer-nogui libreoffice-calc-nogui libreoffice-impress-nogui \
  fonts-liberation fonts-dejavu-core fonts-crosextra-carlito fonts-crosextra-caladea \
  poppler-utils qpdf tesseract-ocr tesseract-ocr-eng ocrmypdf pandoc
apt-get clean
# Fails the image build when the install did not take: worker converts a document to PDF and reads it back.
tmp="$(runuser -u worker -- mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
runuser -u worker -- sh -c "printf 'capability-ok\n' > '$tmp/t.txt'"
runuser -u worker -- env HOME=/home/worker soffice --headless --convert-to pdf --outdir "$tmp" "$tmp/t.txt" >/dev/null
runuser -u worker -- pdftotext "$tmp/t.pdf" - | grep -qF capability-ok
runuser -u worker -- qpdf --version >/dev/null
runuser -u worker -- tesseract --list-langs 2>&1 | grep -qx eng
runuser -u worker -- ocrmypdf --version
runuser -u worker -- pandoc --version >/dev/null
