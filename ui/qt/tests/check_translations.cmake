# Fails if a text in the sources has no translation. lupdate marks new and changed ones as unfinished.
file(COPY_FILE ${TS_FILE} updated.ts)
execute_process(COMMAND ${LUPDATE} ${SOURCE_DIR} -I ${SOURCE_DIR} -silent -no-obsolete -ts updated.ts
    COMMAND_ERROR_IS_FATAL ANY)
file(READ updated.ts updated)
string(REGEX MATCHALL "<source>[^<]*</source>([^<]|<[^t]|<translatorcomment>)*<translation( type=\"unfinished\"|></translation>|/>)" missing "${updated}")
if(missing)
    message(FATAL_ERROR "Not translated, CLAUDE.md tells how to do it:\n${missing}")
endif()
