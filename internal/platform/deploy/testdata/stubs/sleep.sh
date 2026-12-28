#!/bin/bash
# Stub sleep for the deploy script tests: logged, never waits.
echo "sleep $*" >>"$STATE/calls"
