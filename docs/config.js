// Öffentliche Einstellungen des Dashboards. Hier stehen keine Geheimnisse:
// die Web-Client-ID ist öffentlich, Google erlaubt die Anmeldung nur Konten aus der Organisation (App-Typ "Intern").
window.LU_CONFIG = {
  clientId: '888295922107-k2j8od1cfi3a0bhukvemql92q18eksk4.apps.googleusercontent.com',                  // Web-Client-ID aus Google Cloud, Projekt "Laser Upload"
  domain: 'laser-studios.de',
  hub: '_laser-upload',
  repo: 'LaserStudios/laser-upload',
  claimStaleMin: 10,
  machineOnlineMin: 3
};
