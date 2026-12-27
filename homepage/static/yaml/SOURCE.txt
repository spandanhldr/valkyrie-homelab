yaml 2.9.1 from the npm registry (ISC, see LICENSE), bundled into one file with esbuild:
  echo 'import * as YAML from "yaml/browser"; window.YAML = YAML;' > entry.js
  npx esbuild entry.js --bundle --minify --format=iife --target=es2020 --outfile=yaml.min.js
Used by Docker install to read and edit a Compose file before installing it (comments are kept).
