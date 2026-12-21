import { workspace, ExtensionContext } from 'vscode';
import {
  LanguageClient,
  LanguageClientOptions,
  ServerOptions,
} from 'vscode-languageclient/node';

let client: LanguageClient;

function pushConfiguration() {
  if (!client) {
    return;
  }
  const config = workspace.getConfiguration('ferrous-wheel');
  const overflowMode = config.get<string>('verify.overflowMode') || 'unbounded-Z';
  client.sendNotification('workspace/didChangeConfiguration', {
    settings: {
      'ferrous-wheel': {
        verify: {
          overflowMode,
        },
      },
    },
  });
}

export function activate(context: ExtensionContext) {
  const config = workspace.getConfiguration('ferrous-wheel');
  const serverPath = config.get<string>('serverPath') || 'ferrous-wheel';

  const serverOptions: ServerOptions = {
    command: serverPath,
    args: ['lsp'],
  };

  const clientOptions: LanguageClientOptions = {
    documentSelector: [{ scheme: 'file', language: 'ferrous-wheel' }],
  };

  client = new LanguageClient(
    'ferrousWheel',
    'Ferrous Wheel Language Server',
    serverOptions,
    clientOptions
  );

  context.subscriptions.push(
    workspace.onDidChangeConfiguration((e) => {
      if (e.affectsConfiguration('ferrous-wheel.verify.overflowMode')) {
        pushConfiguration();
      }
    })
  );

  client.start().then(() => pushConfiguration());
}

export function deactivate(): Thenable<void> | undefined {
  if (!client) {
    return undefined;
  }
  return client.stop();
}
