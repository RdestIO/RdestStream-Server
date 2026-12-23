// node json.mjs '<expression>' < document.json
// Evaluates the JavaScript expression with the parsed document bound to `o`
// and prints the result: strings raw, everything else as JSON. Exits 1 when
// stdin is not JSON, the expression throws, or the result is undefined.
let input = '';
for await (const chunk of process.stdin) input += chunk;

let result;
try {
  result = new Function('o', `return (${process.argv[2]});`)(JSON.parse(input));
} catch (err) {
  process.stderr.write(`json.mjs: ${err.message}\n`);
  process.exit(1);
}
if (result === undefined) {
  process.stderr.write(`json.mjs: ${process.argv[2]} is undefined\n`);
  process.exit(1);
}
process.stdout.write(`${typeof result === 'string' ? result : JSON.stringify(result)}\n`);
