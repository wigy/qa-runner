# QA Runner

This is a counterpart used by Shipwerk. It provides test server that is able to deploy test servers on demand needed by projects.

## Configuration

We will provide wildcard DNS for the server which is used to handle multiple simultaneous copies of one or more project in different ports. System dynamically allocates and maps requests to the correct app.

Shipwerk can be configured to use one or more such test servers each with different DNS.

## API Access

Shipwerk calls QA Runner and gives repository, access credentials and git hash to launch. It will fetch the repo, build the containers etc and launch the service.

Shipwerk shuts down the app when tests for the given hash has been executed.

## Initial Data

We need some standard way to initialize test data.

## Tech

Written in Go.
