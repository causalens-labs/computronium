---
name: documents
description: Office documents and PDFs with the documents capability (headless LibreOffice, poppler-utils, qpdf, tesseract, ocrmypdf, pandoc). Load when reading, converting, merging, splitting or producing Word, Excel, PowerPoint or PDF files, or extracting text from scans.
---

# documents: office files and PDFs

All CLIs, no GUI. Work in /tmp or ~/src, copy what the user should get to ~/workspace.

## Convert (LibreOffice)

- `soffice --headless --convert-to pdf --outdir out/ file.docx` (also .xlsx, .pptx, .odt, .rtf, .txt, .html). Globs work.
- Between formats: `--convert-to docx file.doc`, `--convert-to xlsx file.csv`, `--convert-to csv file.xlsx` (first sheet only).
- One soffice at a time per profile: a second call while one runs exits silently with no output. Run conversions in sequence.
- The `javaldx` warning is harmless. Fonts: Liberation, Carlito and Caladea stand in for Arial/Times, Calibri and Cambria.
- To read or edit content, convert to text or use a library (python-docx, openpyxl) rather than parsing XML by hand.

## Write (pandoc)

- `pandoc report.md -o report.docx`; `--reference-doc=template.docx` applies a house style.
- PDF: pandoc to docx, then soffice to pdf (no LaTeX installed).
- Add `--sandbox` when converting input you did not write: it stops pandoc reading other files or the network.

## Read PDFs (poppler-utils)

- `pdftotext -layout file.pdf -` keeps columns and tables aligned; `-f N -l M` for a page range.
- `pdfinfo file.pdf` for pages and metadata; `pdfimages -list` shows whether pages are images (a scan).
- `pdftoppm -r 150 -png -f 1 -l 1 file.pdf page` renders a page to look at it.

## Merge, split, rotate (qpdf)

- Merge: `qpdf --empty --pages a.pdf b.pdf -- out.pdf`. Pages: `qpdf in.pdf --pages . 1-3,7 -- out.pdf`.
- Split: `qpdf --split-pages in.pdf page-%d.pdf`. Rotate: `qpdf in.pdf out.pdf --rotate=+90:1-2`.
- Encrypted: `qpdf --decrypt --password=PW in.pdf out.pdf`.

## Scans (OCR)

- Empty `pdftotext` output means a scan: `ocrmypdf --skip-text in.pdf out.pdf` adds a text layer, then `pdftotext out.pdf -`.
- `--skip-text` leaves pages that already have text; `--force-ocr` redoes all; `--deskew --rotate-pages` for crooked scans.
- Images: `ocrmypdf --image-dpi 300 scan.png out.pdf`, or `tesseract scan.png -` for plain text. English only (`eng`).
