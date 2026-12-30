# Directories.
TOOLS_DIR := $(realpath ../../tools)
TOOLS_BIN_DIR := $(TOOLS_DIR)/bin
MDBOOK_INSTALL := $(realpath ../../scripts/ci-install-mdbook.sh)

# Tool versions, pinned to match the preprocessors' tested combination.
MDBOOK_VER := 0.4.52
MDBOOK := $(TOOLS_BIN_DIR)/bin/mdbook
MDBOOK_TOC := $(TOOLS_BIN_DIR)/bin/mdbook-toc
FS_SUMMARY := $(TOOLS_BIN_DIR)/bin/mdbook-fs-summary

export PATH := $(abspath $(TOOLS_BIN_DIR)/bin):$(PATH)

BOOK_DEPS := $(MDBOOK) $(MDBOOK_TOC) $(FS_SUMMARY)

$(MDBOOK) $(MDBOOK_TOC) $(FS_SUMMARY):
	$(MDBOOK_INSTALL) $(MDBOOK_VER) $(TOOLS_BIN_DIR)

.PHONY: serve
serve: $(BOOK_DEPS) ## Run a local web server with the compiled book (localhost:3000).
	$(MDBOOK) serve

.PHONY: build
build: $(BOOK_DEPS) ## Build the book into docs/book/book.
	$(MDBOOK) build

.PHONY: clean
clean: ## Remove the generated book output.
	rm -rf book