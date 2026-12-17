package messaging

// RegisterDeadLetterGaugesOn registers the dead-letter gauge on a given meter, so a test reads it from its
// own manual reader instead of the global provider.
var RegisterDeadLetterGaugesOn = registerDeadLetterGauges
