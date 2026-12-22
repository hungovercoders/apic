---
title: "Lesson 10: Mock an API from its OpenAPI document"
description: "Lesson 10: serve an OpenAPI document as a mock API, run requests against it before the API exists, ask it for any response the document declares, and know what a green run against it proves."
---
**Goal.** Serve an OpenAPI document as a mock API, run requests against
it before the API exists, ask it for any response the document declares,
and say what a green run against it proves and what it does not.

## You will need

- apic installed ([lesson 1](01-first-request.md))
- Port 8090 free. The mock listens there; `--port` picks another.

Nothing else: this lesson brings its own document and needs no running
API, which is the point of it.

## Steps

### 1. Write the document

The usual order on a new API is the contract first and the backend some
weeks later. Until then there is nothing to send a request to, so nobody
finds out that the requests, the tests or the client disagree with the
contract. Here is such a contract, for a small bookshop: three
operations, a `Book` schema with examples, two named examples for one
book, and a `404`:

<!-- learn -->
```sh
cat > books-openapi.yaml <<'EOF'
openapi: 3.0.3
info:
  title: Books API
  version: 1.0.0
servers:
  - url: http://localhost:8090
paths:
  /books:
    get:
      operationId: listBooks
      summary: List books
      responses:
        "200":
          description: The books on the shelf
          content:
            application/json:
              schema:
                type: array
                items:
                  $ref: "#/components/schemas/Book"
    post:
      operationId: addBook
      summary: Add a book
      requestBody:
        required: true
        content:
          application/json:
            schema:
              $ref: "#/components/schemas/NewBook"
      responses:
        "201":
          description: The book as stored
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Book"
  /books/{bookId}:
    get:
      operationId: getBook
      summary: Fetch one book
      parameters:
        - name: bookId
          in: path
          required: true
          schema:
            type: string
            example: "1"
      responses:
        "200":
          description: The book
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Book"
              examples:
                novel:
                  value: { id: "1", title: "Middlemarch", inStock: true }
                soldOut:
                  value: { id: "2", title: "Dubliners", inStock: false }
        "404":
          description: No such book
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Error"
components:
  schemas:
    NewBook:
      type: object
      required: [title]
      properties:
        title:
          type: string
          example: Middlemarch
    Book:
      type: object
      required: [id, title, inStock]
      properties:
        id:
          type: string
          example: "1"
        title:
          type: string
          example: Middlemarch
        inStock:
          type: boolean
          default: true
    Error:
      type: object
      required: [error]
      properties:
        error:
          type: string
          example: not found
EOF
```

### 2. Serve it

`apic mock` reads the document and answers for it. It runs until you
stop it, so start it in the background and keep its process id (in a
terminal of your own, `apic mock books-openapi.yaml` in a second window
is the same thing):

<!-- learn -->
```sh
apic mock books-openapi.yaml > mock.log 2>&1 < /dev/null &
echo $! > mock.pid
sleep 1
cat mock.log
```

```
mock api listening on http://localhost:8090 · 3 routes from books-openapi.yaml
  GET   /books           200
  POST  /books           201
  GET   /books/{bookId}  200
try: apic run <request> --var baseUrl=http://localhost:8090
```

One line per operation, with the status it answers by default: the first
2xx response the document declares. There is no configuration and no
stub file. The document is the whole input.

### 3. Run requests against it

The requests can be written by hand, as in every lesson so far. With a
document to hand, [lesson 9](09-import-export.md)'s importer writes the
first draft, and the one-line `apic.yaml` selects the environment it
wrote:

<!-- learn -->
```sh
apic import books-openapi.yaml -o books-api
printf 'env: dev\n' > books-api/apic.yaml
```

```
wrote books-api/api.http
wrote books-api/http-client.env.json (baseUrl = http://localhost:8090)
3 request(s) generated; run `apic list -C books-api` to see them
note  books-api/http-client.env.json is read when books-api is the project (-C books-api); run from here, the requests use this directory's env file instead
```

`baseUrl` came from the document's `servers`, which is where the mock is
listening, so the draft runs as it stands:

<!-- learn -->
```sh
apic run list-books -C books-api
```

```
GET http://localhost:8090/books
200 OK · 0 ms · 75 B

[
  {
    "id": "1",
    "title": "Middlemarch",
    "inStock": true
  }
]

✓ status == 200
```

Nobody wrote that body. The response declares an array of `Book`, so the
mock built one element from the schema: the `example` of `id` and
`title`, the `default` of `inStock`. Where a response has examples of its
own, the mock serves the first:

<!-- learn -->
```sh
apic run get-book -C books-api --var bookId=1
```

```
GET http://localhost:8090/books/1
200 OK · 0 ms · 61 B

{
  "id": "1",
  "title": "Middlemarch",
  "inStock": true
}

✓ status == 200
```

That is `novel`, the first named example. The same call gives the same
answer every time, so an assertion on it is stable.

### 4. Ask for another documented response

A happy path is half a contract. The document also promises a sold-out
book and a `404`, and the mock serves any response the document declares
when the request asks for it with a `Prefer` header line:
`Prefer: example=<name>` picks a named example, and `Prefer: code=<status>`
picks a response. Put both in a file of their own, with the assertions
the document lets you make:

<!-- learn -->
```sh
cat > books-api/contract.http <<'EOF'
### A book that is sold out
# @name sold-out-book
# @assert status == 200
# @assert body.$.inStock == false
GET {{baseUrl}}/books/2
Prefer: example=soldOut

### A book that does not exist
# @name missing-book
# @assert status == 404
# @assert body.$.error == "not found"
GET {{baseUrl}}/books/999
Prefer: code=404
EOF
```

<!-- learn -->
```sh
apic run sold-out-book missing-book -C books-api
```

```
GET http://localhost:8090/books/2
200 OK · 0 ms · 60 B

{
  "id": "2",
  "title": "Dubliners",
  "inStock": false
}

✓ status == 200
✓ body.$.inStock == false

GET http://localhost:8090/books/999
404 Not Found · 0 ms · 27 B

{
  "error": "not found"
}

✓ status == 404
✓ body.$.error == not found

✓ sold-out-book  200  0 ms
✓ missing-book   404  0 ms

2 passed · 2 requests · 0 ms
```

`Prefer` is an ordinary request header, so the file stays valid for every
other `.http` client, and a real API ignores it.

### 5. Ask for something the document does not have

The mock never invents. Ask it for a response the document does not
declare and it says so, with a status of its own:

<!-- learn -->
```sh
cat > books-api/scratch.http <<'EOF'
### A response the document does not declare
# @name server-error
GET {{baseUrl}}/books
Prefer: code=500
EOF
apic run server-error -C books-api
rm books-api/scratch.http
```

```
GET http://localhost:8090/books
406 Not Acceptable · 0 ms · 60 B

{
  "error": "the document has no 500 response for GET /books"
}
```

A path the document does not have is a `404` and a method it does not
have on a known path is a `405`, each with a JSON body that names what
is missing. That is how a typo in a request shows up: as a refusal that
quotes the document, not as a made-up answer.

### 6. Know what it keeps: nothing

Add a book, then list the books:

<!-- learn -->
```sh
apic run add-book list-books -C books-api | tail -4
```

```
✓ add-book    201  0 ms
✓ list-books  200  0 ms

2 passed · 2 requests · 0 ms
```

Both pass, and the list still holds one book, the schema's example: the
`POST` answered with the document's response, not with what was sent,
and the `GET` after it knows nothing of it. The mock keeps no state. It
does read what you send: a request the document does not allow, a body
missing a required property or a secured operation with no token, is
refused with a 4xx that says what broke.

So be clear about what a green run here proves. The requests and the
document agree: the paths, the methods, the status codes and the shapes
match, and the assertions are ones the contract supports. It proves
nothing about the API, because there is none yet. When the backend
exists, change `baseUrl` in the env file, or pass `--var baseUrl=...` for
one run, and the same files run against it. That run is the one that
tests the API.

## Checkpoint

Every request in the project passes against the document:

<!-- learn -->
```sh
apic run api.http contract.http -C books-api --var bookId=1 --json | grep -c '"ok":true'
```

```
5
```

Then stop the mock:

<!-- learn -->
```sh
kill "$(cat mock.pid)"
```

## Exercise

The document says nothing yet about a book that is being reprinted. Add a
third named example, `reprinting`, to `GET /books/{bookId}`, with
`inStock: false` and a title of your choice, and a request in
`contract.http` that asks for it and asserts on the title. The mock reads
the document when it starts, so restart it to pick the change up.

<details>
<summary>Solution</summary>

In `books-openapi.yaml`, under the `examples` of the `200` response:

```yaml
                reprinting:
                  value: { id: "3", title: "Persuasion", inStock: false }
```

In `books-api/contract.http`:

```http
### A book that is being reprinted
# @name reprinting-book
# @assert status == 200
# @assert body.$.title == "Persuasion"
GET {{baseUrl}}/books/3
Prefer: example=reprinting
```

```sh
apic mock books-openapi.yaml     # in another terminal, after stopping the first
apic run reprinting-book -C books-api
```

Before the restart the same request answers `406`, with a body saying
the `200` response has no example named `reprinting`: the mock quotes the
document it loaded, not the file on disk.

</details>

## Going further

- [`apic mock`](../cli.md#apic-mock), how a response is chosen and built,
  media types and the `Accept` header, a `servers` URL with a path, and
  `--json` for a script that waits for the mock to listen
- [`apic demo`](../cli.md#apic-demo), the stateful fake the rest of the
  course runs against, for when a test needs what it created to still be
  there
- [Comparison](../comparison.md#deliberately-not-planned), for what the
  mock will not grow into

<details>
<summary>Episode script</summary>

**Length.** 7 minutes.

**Cold open (0:00).** An OpenAPI document in an editor and an empty
terminal. "The contract is agreed. The API is three weeks away. Here is
how you run against it today."

**Talking points.**

1. The document: three operations, examples in the schema, two named
   examples, a 404.
2. `apic mock`: one line per operation, no configuration.
3. The import, the one-line `apic.yaml`, and two green runs: a body
   built from the schema, and the first named example.
4. `Prefer: example=` and `Prefer: code=`: the sold-out book and the
   404, in a file of their own.
5. What it refuses: a response the document does not declare is a 406
   that quotes the document.
6. No state: add a book, list the books, still one. What a green run
   proves and what it does not.
7. Checkpoint, then the reprinting exercise.

**Shot list.** One terminal, 100x30, font size 16, the docs theme.
No tape for this lesson: the episode's own clips record it. Zoom on
the `Prefer` line of each request and on the 406 body.

**Chapters.** `0:00 A contract and no API` · `0:35 Serve the document`
· `1:30 Run against it` · `3:00 Another documented response` · `4:20
What it refuses` · `5:00 No state` · `6:00 Checkpoint and exercise`.

**Description.** From the [episode template](https://github.com/hungovercoders/apic/blob/main/docs/learn/_episode-template.md).

</details>
