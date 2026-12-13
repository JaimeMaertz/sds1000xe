// Starts siglent-sds-mcp's scope simulator (an independent implementation
// of the scope's SCPI socket, by another author) on a fixed port, so the
// Go library can be tested against it:
//
//   SIGLENT_SDS_MCP=/path/to/siglent-sds-mcp node testdata/sim-launch.mjs 15025 &
//   SDS_SIM_ADDR=127.0.0.1:15025 go test -run Simulator ./...
//
// Needs a checkout of https://github.com/MagnusJohansson/siglent-sds-mcp
// with its dependencies installed, and the simulator compiled once:
//   cd siglent-sds-mcp && npm install && npx tsc tests/simulator/sds-simulator.ts \
//     --outDir build-sim --module nodenext --target es2022
import { pathToFileURL } from "node:url";
import * as path from "node:path";
import * as net from "node:net";

const repo = process.env.SIGLENT_SDS_MCP;
if (!repo) {
  console.error("set SIGLENT_SDS_MCP to your siglent-sds-mcp checkout");
  process.exit(2);
}
const sim = path.resolve(repo, "build-sim/sds-simulator.js");
const { SdsSimulator } = await import(pathToFileURL(sim).href);

const port = Number(process.argv[2] ?? 15025);
const s = new SdsSimulator();
// start() listens on an ephemeral port on 127.0.0.1; put a fixed-port relay
// in front of it so the caller knows where to connect.
const inner = await s.start();
net.createServer((c) => {
  const u = net.connect(inner, "127.0.0.1");
  c.pipe(u).pipe(c);
  c.on("error", () => u.destroy());
  u.on("error", () => c.destroy());
}).listen(port, "127.0.0.1", () => console.log(`simulator on ${port} (inner ${inner})`));
