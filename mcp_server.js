const { Client } = require("@modelcontextprotocol/sdk/client/index.js"); // Not needed for server
const { Server } = require("@modelcontextprotocol/sdk/server/index.js");
const { StdioServerTransport } = require("@modelcontextprotocol/sdk/server/stdio.js");
const { CallToolRequestSchema, ListToolsRequestSchema } = require("@modelcontextprotocol/sdk/types.js");
const { spawn } = require("child_process");
const path = require("path");

const server = new Server(
  { name: "xml-cleaner-server", version: "1.0.0" },
  { capabilities: { tools: {} } }
);

server.setRequestHandler(ListToolsRequestSchema, async () => ({
  tools: [
    {
      name: "clean_xml_folder",
      description: "Clean up XML files (remove blank lines, pretty print) in a specific folder",
      inputSchema: {
        type: "object",
        properties: {
          folderPath: { type: "string", description: "Path to the folder containing XML files" }
        },
        required: ["folderPath"]
      }
    }
  ]
}));

server.setRequestHandler(CallToolRequestSchema, async (request) => {
  if (request.params.name === "clean_xml_folder") {
    const folderPath = request.params.arguments.folderPath;
    const exePath = path.join(__dirname, "xpp.exe");

    return new Promise((resolve) => {
      const child = spawn(exePath, ["-path", folderPath, "-nobackup"]);
      let output = "";

      child.stdout.on("data", (data) => { output += data.toString(); });
      child.stderr.on("data", (data) => { output += data.toString(); });

      child.on("close", (code) => {
        resolve({
          content: [{ type: "text", text: `XPP Output (Exit Code ${code}):\n${output}` }]
        });
      });
    });
  }
  throw new Error("Tool not found");
});

const transport = new StdioServerTransport();
server.connect(transport);
