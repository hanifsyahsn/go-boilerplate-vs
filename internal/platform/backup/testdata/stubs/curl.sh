#!/bin/bash
# Stub curl: logs its arguments and its standard input (where the script puts the bot token), sends nothing.
{ echo "curl $*"; echo "curl stdin: $(cat)"; } >>"$STATE/calls"
