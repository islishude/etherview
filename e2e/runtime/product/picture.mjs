import { readFileSync } from "node:fs";
import { createServer } from "node:https";

const png = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=",
  "base64",
);
createServer(
  { cert: readFileSync("/fixture/cert.pem"), key: readFileSync("/fixture/key.pem") },
  (req, res) => {
    const path = req.url;
    const origin = "https://picture.example";
    if (path.endsWith(".png")) {
      res.writeHead(200, { "Content-Type": "image/png" });
      res.end(png);
    } else if (path === "/picture/missing") {
      res.writeHead(404);
      res.end();
    } else {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ name: path.split("/").at(-1), image: origin + path + ".png" }));
    }
  },
).listen(443, "0.0.0.0");
