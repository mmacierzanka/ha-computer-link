#pragma once

#include <QLocale>

// Loads the first of these languages that the program is translated into, also for the texts that Qt supplies.
void installTranslations(const QStringList &languages = QLocale::system().uiLanguages());
