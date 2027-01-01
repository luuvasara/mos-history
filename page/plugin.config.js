// MOS reads this file as the plugin's manifest, and reads it as text: name, displayName,
// version and the other fields are matched as `key: 'literal'`, so nothing here is computed.
// The name and title are those of ../name.sh; page/test/view.test.js compares the name.
// homepage, support and author are written once, in ../plugins/history.json; the
// build adds them to the manifest.
export default {
  name: 'history',
  displayName: 'History',
  description: 'Graphs of processor, memory, network, temperatures, voltages, fans, UPS and pool use over time.',
  version: '2027.101.1',
  // Empty: the Plugins page then draws the package's icon.png, the picture the hub shows.
  icon: '',
  // MOS offers this plugin as a card on the Dashboard.
  widget: true,
};
