# gemtext-converter

A small web app for turning web pages and pasted text into editable Gemtext.

The app is written in Go and stores its data as JSON files in a directory. It
runs as a standalone app with a single owner password, or in Cloud in a Bottle
using owner SSO.

## Run it

```sh
go run .
```

Open `http://localhost:8080` and choose the owner password on first use. Data
is stored in `./data`; set `DATA_DIR` to put it elsewhere.

The app accepts public HTML pages, Markdown, HTML, and plain text. It does not
run JavaScript or import PDFs and office documents.

## Cloud in a Bottle

Deploy the repository using its `openhost.toml`. Owner pages use Cloud in a
Bottle SSO. Public documents are available at `/p/<id>`, with their exact
Gemtext at `/p/<id>.gmi`.
