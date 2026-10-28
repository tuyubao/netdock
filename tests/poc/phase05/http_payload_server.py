import argparse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Handler(BaseHTTPRequestHandler):
    payload_size = 0

    def do_GET(self):
        body = b"N" * self.payload_size
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, fmt, *args):
        pass


parser = argparse.ArgumentParser()
parser.add_argument("--size", type=int, required=True)
args = parser.parse_args()
Handler.payload_size = args.size
ThreadingHTTPServer(("0.0.0.0", 9001), Handler).serve_forever()
