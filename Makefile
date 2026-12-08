.PHONY: bin/xdcc

# go build is incremental, so always run it (make cannot glob nested dirs)
bin/xdcc:
	go build -o bin/xdcc ./cmd
