# Client architecture

The Lynx client uses ReactLynx and TypeScript. Mobile and desktop clients access the Go backend over HTTP. The full server embeds Lynx Web and serves the API on the same origin.

<a id="deployment-modes"></a>

## Deployment modes

Standard clients connect to a separate server. Bundle clients can also run locally. Mobile apps start the backend through gomobile. Desktop apps launch the bundled Go executable as a subprocess.

<a id="platform-adaptation"></a>

## Platforms and development

- [Build and run Lynx](player-lynx/build-and-run.md)
- [Clients](clients.md)
- [Bundle](bundle-mode.md)
